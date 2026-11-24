// ModService is the mod lifecycle orchestrator and the single source of truth
// for installed mods: the GUI, the CLI and the public API all go through it, so
// there is exactly one implementation of "what does enabling a mod do".
//
// It depends on narrow interfaces, not on the concrete cache, registry, locator
// or deployer, which is what lets the whole lifecycle — rollback paths included
// — be exercised against fakes without a game install, a network or an archive.
//
// A mod's payload is extracted into manager storage, never into the game folder:
// <storage>/<game id>/<mod id>/<version>. The game folder only ever receives
// symlinks (or copies) pointing at that payload.
//
// A Pre* hook failure is fatal and rolls the operation back; a Post* hook failure
// is only published as EventHookFailed, because the database row is committed by
// then and reporting "install failed" for an installed mod would be worse than
// the log noise.
package services

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ChocolateNao/darktide-mod-manager/internal/games"
	manifestpkg "github.com/ChocolateNao/darktide-mod-manager/internal/manifest"
	"github.com/ChocolateNao/darktide-mod-manager/internal/platform"
	"github.com/ChocolateNao/darktide-mod-manager/internal/storage"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/domain"
	appErrors "github.com/ChocolateNao/darktide-mod-manager/pkg/errors"
	"github.com/rs/zerolog"
)

func checkInitialized(s *ModService) error {
	if s == nil || s.deps.Index == nil {
		return appErrors.New(appErrors.ErrCodeInvalidArgument,
			"mod service is not initialised")
	}

	return nil
}

// defaultLoadOrderFile is the load order file name used when the active game
// is not registered (an empty registry during tests, for example).
const defaultLoadOrderFile = "mod_load_order.txt"

// SourceProvider resolves a source id to a live source. services.SourceRegistry
// satisfies it.
type SourceProvider interface {
	Get(ctx context.Context, id string) (domain.ModSource, error)
}

// ModLatestFinder is implemented by sources that can name the newest version of
// a mod page, which can be newer than the installed file.
type ModLatestFinder interface {
	LatestMod(ctx context.Context, mod *domain.Mod) (*domain.Mod, error)
}

// ModCache is the slice of CacheManager the mod lifecycle needs. CacheKey is the
// package-level function of the same name, not a method, so it is not listed.
type ModCache interface {
	GetOrDownload(ctx context.Context, mod *domain.Mod) (string, error)
	// Release drops one reference to a cached blob.
	Release(ctx context.Context, hash string) error
	// Remove deletes a cached blob outright.
	Remove(ctx context.Context, hash string) error
}

// PhaseRunner is the slice of HookExecutor the lifecycle needs: it runs a whole
// phase of a mod's hooks, where a HookRunner executes one script.
type PhaseRunner interface {
	ExecutePhase(
		ctx context.Context,
		phase domain.HookPhase,
		hooks domain.ModHooks,
		mod *domain.Mod,
	) error
}

// ModIndex is the persistence contract for installed mods, restated from
// storage.ModRepository so a test can supply a much smaller fake. The *ByGame
// methods scope a query to one game id; the unscoped ones stay available for
// cross-game views.
type ModIndex interface {
	Save(ctx context.Context, m *domain.Mod) error
	GetByID(ctx context.Context, id string) (*domain.Mod, error)
	List(ctx context.Context) ([]domain.Mod, error)
	ListEnabled(ctx context.Context) ([]domain.Mod, error)
	ListByGame(ctx context.Context, gameID string) ([]domain.Mod, error)
	ListEnabledByGame(ctx context.Context, gameID string) ([]domain.Mod, error)
	UpdateEnabled(ctx context.Context, id string, enabled bool) error
	UpdatePriority(ctx context.Context, id string, priority int) error
	SaveFiles(ctx context.Context, modID string, files []domain.ModFile) error
	GetFilesByMod(ctx context.Context, modID string) ([]domain.ModFile, error)
	Delete(ctx context.Context, id string) error
	SetLoadOrder(ctx context.Context, ids []string) error
	SetLoadOrderForGame(ctx context.Context, gameID string, ids []string) error
	LoadOrder(ctx context.Context) ([]string, error)
	LoadOrderByGame(ctx context.Context, gameID string) ([]string, error)
	Count(ctx context.Context) (int, error)
}

// ModLocator is the slice of GameLocator the lifecycle needs.
type ModLocator interface {
	// Active returns the game definition and settings the manager is
	// currently operating for.
	Active() (domain.GameDefinition, domain.GameSettings, error)
	// Current returns the game installation in use, or ErrGameNotFound.
	Current(ctx context.Context) (*domain.GameInstallation, error)
	// GetModsPath resolves the mods folder for an installation.
	GetModsPath(install *domain.GameInstallation) (string, error)
	// Installations lists the detected installations of every registered game.
	Installations(ctx context.Context) ([]domain.GameInstallation, error)
}

// FileDeployer is the slice of platform.Deployer the lifecycle needs.
type FileDeployer interface {
	Mode() platform.DeployMode
	ModeFor(preferred string) platform.DeployMode
	DeployAs(srcDir, dstDir string, mode platform.DeployMode) error
	UndeployEntries(dstDir string, names []string) (int, error)
	VerifyFolder(dstDir string) (map[string]platform.LinkState, int, error)
	Repair(srcDir, dstDir string) ([]string, error)
	Owns(dstDir, name string) bool
}

// ArchiveExtractor is the slice of storage.ArchiveExtractor the lifecycle needs.
type ArchiveExtractor interface {
	Extract(ctx context.Context, archivePath, destDir string) (storage.ExtractionResult, error)
}

// ModServiceDeps wires the orchestrator. Every field is optional except Index,
// which is the only thing without a sensible in-memory default.
type ModServiceDeps struct {
	Extractor   ArchiveExtractor
	Cache       ModCache
	Index       ModIndex
	Hooks       PhaseRunner
	Locator     ModLocator
	Deployer    FileDeployer
	Sources     SourceProvider
	Config      ConfigStore
	Events      EventSink
	Clock       Clock
	Logger      *zerolog.Logger
	Platform    domain.Platform
	StoragePath string
}

// InstallOptions tunes Install and Reinstall.
type InstallOptions struct {
	Enable     *bool
	SourceData map[string]any
	Force      bool
	PurgeCache bool
	// Updates publish their own events; install events would add a second
	// status row that nothing closes when the download fails.
	suppressInstallEvents bool
}

// mergeSourceData copies entries from extra into a mod's SourceData, leaving
// values the source already published in place: the source's record is the
// authority on the mod, so a caller repeating or contradicting a key is
// ignored. What it does add is what the platform cannot know, such as the
// one-time authorization a keyed link carries.
func mergeSourceData(mod *domain.Mod, extra map[string]any) {
	if mod == nil || len(extra) == 0 {
		return
	}

	if mod.SourceData == nil {
		mod.SourceData = make(map[string]any, len(extra))
	}

	for key, value := range extra {
		if strings.TrimSpace(key) == "" {
			continue
		}

		if _, exists := mod.SourceData[key]; exists {
			continue
		}

		mod.SourceData[key] = value
	}
}

// UninstallOptions tunes UninstallMod.
type UninstallOptions struct {
	// PurgeCache deletes the downloaded archive as well.
	PurgeCache bool
	// Trash moves an external mod to the desktop trash instead of deleting it.
	Trash bool
}

// ModLinkStatus describes one mod's deployed links in the game folder.
type ModLinkStatus struct {
	Entries map[string]platform.LinkState `json:"entries"`
	ModID   string                        `json:"mod_id"`
	Damaged int                           `json:"damaged"`
}

// ConflictResolution says how a caller wants a reported conflict settled.
type ConflictResolution int

const (
	// ResolutionUnset is the zero value and is rejected.
	ResolutionUnset ConflictResolution = iota
	// ResolutionKeepBoth accepts the conflict as intentional and does nothing.
	ResolutionKeepBoth
	// ResolutionDisableModA / B disable the corresponding mod.
	ResolutionDisableModA
	ResolutionDisableModB
	// ResolutionUninstallModA / B uninstall the corresponding mod.
	ResolutionUninstallModA
	ResolutionUninstallModB
	// ResolutionReorder moves a load-order report's dependency before the mod
	// that needs it.
	ResolutionReorder
)

// String renders the resolution for error messages and CLI output.
func (r ConflictResolution) String() string {
	switch r {
	case ResolutionKeepBoth:
		return "keep-both"
	case ResolutionDisableModA:
		return "disable-mod-a"
	case ResolutionDisableModB:
		return "disable-mod-b"
	case ResolutionUninstallModA:
		return "uninstall-mod-a"
	case ResolutionUninstallModB:
		return "uninstall-mod-b"
	case ResolutionReorder:
		return "reorder"
	default:
		return "unset"
	}
}

// ParseConflictResolution turns the textual form of a resolution back into the
// value, reporting false for anything it does not recognise. The value crosses
// that boundary as a string — JSON over the Wails bridge, a flag argument on the
// command line — so dashes, underscores, spaces and case are all normalised: a
// hand-typed flag argument is where a hyphen gets typed as an underscore.
func ParseConflictResolution(text string) (ConflictResolution, bool) {
	normalized := strings.ToLower(strings.TrimSpace(text))

	normalized = strings.ReplaceAll(normalized, "_", "-")
	switch normalized {
	case "keep-both":
		return ResolutionKeepBoth, true
	case "disable-mod-a":
		return ResolutionDisableModA, true
	case "disable-mod-b":
		return ResolutionDisableModB, true
	case "uninstall-mod-a":
		return ResolutionUninstallModA, true
	case "uninstall-mod-b":
		return ResolutionUninstallModB, true
	case "reorder":
		return ResolutionReorder, true
	default:
		// ResolutionUnset is rejected downstream anyway, so accepting it here
		// would only make ResolveConflict report a vaguer complaint.
		return ResolutionUnset, false
	}
}

// ModService is the orchestrator described in the package comment.
type ModService struct {
	now    Clock
	log    *zerolog.Logger
	ops    *opTable
	active map[string]*updateRun
	deps   ModServiceDeps
	mu     sync.Mutex
}

// updateRun tracks an in-flight ApplyUpdate so CancelUpdate has something to
// cancel.
type updateRun struct {
	// ctx is set by updateContext right after beginUpdate, so it is nil for the
	// instant between the two.
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	// cancelled records a CancelUpdate that arrived before updateContext ran, so
	// a cancel landing in that window is honoured instead of dropped.
	cancelled bool
}

// NewModService builds the orchestrator. A nil Index is rejected: without it
// there is no state to orchestrate, and failing here beats nil-panicking later.
func NewModService(deps ModServiceDeps) (*ModService, error) {
	if deps.Index == nil {
		return nil, appErrors.New(appErrors.ErrCodeInvalidArgument, "mod service needs a mod index")
	}

	if deps.Platform == "" {
		deps.Platform = domain.CurrentPlatform()
	}

	if deps.Clock == nil {
		deps.Clock = time.Now
	}

	return &ModService{
		deps:   deps,
		now:    deps.Clock,
		log:    loggerOf(deps.Logger),
		ops:    newOpTable(),
		active: make(map[string]*updateRun),
	}, nil
}

// ListMods returns the installed mods of the active game in the index's
// canonical order.
func (s *ModService) ListMods(ctx context.Context) ([]domain.Mod, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	gameID, err := s.activeGameID()
	if err != nil {
		return nil, err
	}

	mods, err := s.deps.Index.ListByGame(ctx, gameID)
	if err != nil {
		return nil, err
	}

	return s.scanGameFolder(ctx, gameID, mods)
}

// GetMod returns one installed mod, or ErrModNotFound.
func (s *ModService) GetMod(ctx context.Context, id string) (*domain.Mod, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	id = strings.TrimSpace(id)
	if id == "" {
		return nil, appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	return s.deps.Index.GetByID(ctx, id)
}

// InstallMod installs a mod and, unless told otherwise, enables it when a game
// mods folder resolves.
func (s *ModService) InstallMod(ctx context.Context, sourceID, modID string) (*domain.Mod, error) {
	return s.Install(ctx, sourceID, modID, InstallOptions{})
}

// Install is InstallMod with explicit options.
func (s *ModService) Install(
	ctx context.Context,
	sourceID, modID string,
	opts InstallOptions,
) (*domain.Mod, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	sourceID = strings.TrimSpace(sourceID)
	modID = strings.TrimSpace(modID)

	if sourceID == "" {
		return nil, appErrors.New(
			appErrors.ErrCodeInvalidArgument,
			"source id is required to install a mod",
		)
	}

	if modID == "" {
		return nil, appErrors.New(
			appErrors.ErrCodeInvalidArgument,
			"mod id is required to install a mod",
		)
	}

	if s.deps.Sources == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeSourceUnavailable,
			"no source registry is configured",
		)
	}

	src, err := s.deps.Sources.Get(ctx, sourceID)
	if err != nil {
		return nil, err
	}

	if src == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeSourceNotFound,
			"source %q resolved to nothing",
			sourceID,
		)
	}

	remote, err := src.GetMod(ctx, modID)
	if err != nil {
		return nil, err
	}

	if remote == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeModNotFound,
			"source %q has no mod %q",
			sourceID,
			modID,
		)
	}
	// The resolved remote goes straight to install: it may name a different file
	// than the id the caller passed, which is what a page-wide lookup exists for.
	installed, err := s.installRemote(ctx, sourceID, remote, opts)
	if err != nil {
		return nil, err
	}

	s.enforceInstalledConflicts(ctx, installed)

	return installed, nil
}

// installRemote records and deploys a mod the source already resolved.
//
// A source can publish several files for one mod page. They share a source mod
// id, so a different file replaces the installed family instead of adding a
// second row the game cannot load.
func (s *ModService) installRemote(
	ctx context.Context,
	sourceID string,
	remote *domain.Mod,
	opts InstallOptions,
) (*domain.Mod, error) {
	if remote == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeModNotFound,
			"source %q returned no mod",
			sourceID,
		)
	}

	installed := remote.Clone()
	installed.SourceID = sourceID

	installed.ID = strings.TrimSpace(installed.ID)
	if installed.ID == "" {
		return nil, appErrors.New(
			appErrors.ErrCodeInvalidMod,
			"source %q returned a mod with no id",
			sourceID,
		)
	}

	// The mod belongs to the game that is active right now; every later
	// scoping decision (listing, load order, payload path) reads this id.
	gameID, err := s.activeGameID()
	if err != nil {
		return nil, err
	}

	installed.GameID = gameID

	mergeSourceData(installed, opts.SourceData)
	// A source may pin the install mode in the data it published.
	if modeStr, ok := installed.SourceData["install_mode"].(string); ok {
		mode := domain.ModInstallMode(strings.TrimSpace(modeStr))
		if mode.Valid() {
			installed.InstallMode = mode
		}
	}

	// Every file of one mod page shares this lock, so two files cannot both pass
	// the "already installed" check before either records its row.
	releaseFamily, err := s.ops.acquire(ctx, installed.SourceModID())
	if err != nil {
		return nil, err
	}
	defer releaseFamily()

	existing, duplicates, err := s.installedFamily(ctx, gameID, installed)
	if err != nil {
		return nil, err
	}

	// The id names the file being installed, so a replacement adopts the new
	// file's id. Keeping the old one would leave the record pointing at a file
	// whose version is no longer the payload on disk.
	if existing != nil && existing.ID != installed.ID {
		releaseExisting, err := s.ops.acquire(ctx, existing.ID)
		if err != nil {
			return nil, err
		}
		defer releaseExisting()
	}

	// Enable and uninstall lock the installed id, which differs from the family
	// lock when the source publishes several files for one page.
	if installed.ID != installed.SourceModID() {
		release, err := s.ops.acquire(ctx, installed.ID)
		if err != nil {
			return nil, err
		}
		defer release()
	}

	s.log.Debug().
		Str("op", "install").
		Str("source", sourceID).
		Str("mod", installed.ID).
		Str("version", installed.Version).
		Msg("installing mod")

	if existing != nil && !opts.Force {
		return nil, appErrors.New(appErrors.ErrCodeModAlreadyExists,
			"mod %q is already installed", userLabel(existing))
	}

	// A reinstall replaces the archive the record held, so its reference goes
	// before the new download takes one. A different file keeps its reference
	// until the install succeeds and the old record is retired.
	if existing != nil && existing.ID == installed.ID {
		s.releaseArchive(ctx, existing)
	}

	root, err := s.storageRoot()
	if err != nil {
		return nil, err
	}

	target := domain.ModStoragePath(root, installed.GameID, installed.ID, installed.Version)

	// Pre-install hooks see a mod that is not yet on disk, so their LocalPath is
	// empty, not pointing at a folder that is about to be replaced.
	if !opts.suppressInstallEvents {
		s.publish(Event{
			Type: EventModInstallStarted, ModID: installed.ID, ModName: installed.Name,
			SourceID: sourceID, Data: installEventData{Version: installed.Version, Path: target},
		})
	}

	if err := s.runHooks(ctx, domain.PhasePreInstall, installed); err != nil {
		return nil, err
	}

	archive, hash, err := s.fetchArchive(ctx, installed)
	if err != nil {
		return nil, err
	}

	if opts.PurgeCache {
		defer s.discardArchive(ctx, installed, hash)
	}

	files, err := s.unpack(ctx, archive, target)
	if err != nil {
		return nil, err
	}

	if err := s.place(ctx, installed, sourceID, target, hash, files, existing, opts); err != nil {
		return nil, err
	}

	if existing != nil && existing.ID == installed.ID {
		s.retireSupersededPayload(ctx, existing, installed)
	}

	stale := duplicates
	if existing != nil && existing.ID != installed.ID {
		stale = append(stale, existing)
	}

	if s.retireDuplicateFamilyMembers(ctx, installed, stale) {
		if err := s.syncLoadOrderFile(ctx); err != nil {
			s.log.Warn().
				Err(err).
				Str("op", "install").
				Str("mod", installed.ID).
				Msg("could not sync the load order after retiring replaced files")
		}
	}

	return installed, nil
}

// installedFamily finds the installed mods that share a source mod family with
// candidate. The exact id wins; otherwise the newest version is the replacement
// target, and the rest are duplicates to retire.
func (s *ModService) installedFamily(
	ctx context.Context,
	gameID string,
	candidate *domain.Mod,
) (*domain.Mod, []*domain.Mod, error) {
	if candidate == nil {
		return nil, nil, nil
	}

	mods, err := s.deps.Index.ListByGame(ctx, gameID)
	if err != nil {
		return nil, nil, err
	}

	family := candidate.SourceModID()

	var members []*domain.Mod

	for i := range mods {
		m := &mods[i]
		if m.External || m.SourceID != candidate.SourceID || m.SourceModID() != family {
			continue
		}

		members = append(members, m)
	}

	if len(members) == 0 {
		return nil, nil, nil
	}

	existing := members[0]

	for _, m := range members[1:] {
		switch {
		case m.ID == candidate.ID:
			existing = m
		case existing.ID != candidate.ID &&
			domain.CompareVersions(m.Version, existing.Version) > 0:
			existing = m
		}
	}

	duplicates := make([]*domain.Mod, 0, len(members)-1)

	for _, m := range members {
		if m.ID != existing.ID {
			duplicates = append(duplicates, m)
		}
	}

	return existing, duplicates, nil
}

// retireDuplicateFamilyMembers removes the extra rows a same-family install
// leaves behind. The payload is deleted only when it is a separate folder from
// the one just installed. It reports whether it removed anything.
func (s *ModService) retireDuplicateFamilyMembers(
	ctx context.Context,
	current *domain.Mod,
	duplicates []*domain.Mod,
) bool {
	if len(duplicates) == 0 {
		return false
	}

	removed := false

	for _, duplicate := range duplicates {
		if duplicate == nil || duplicate.ID == "" || duplicate.ID == current.ID {
			continue
		}

		// The row is about to vanish, so its links have to go first or nothing
		// remembers which entries belonged to it.
		if duplicate.Enabled {
			if err := s.undeploy(ctx, duplicate); err != nil {
				s.log.Warn().
					Err(err).
					Str("op", "install").
					Str("mod", current.ID).
					Str("duplicate", duplicate.ID).
					Msg("could not undeploy a duplicate install")
			}
		}

		if err := s.deps.Index.Delete(ctx, duplicate.ID); err != nil {
			s.log.Warn().
				Err(err).
				Str("op", "install").
				Str("mod", current.ID).
				Str("duplicate", duplicate.ID).
				Msg("could not remove a duplicate install")

			continue
		}

		removed = true

		if duplicate.LocalPath != "" &&
			!domain.PathsEqual(duplicate.LocalPath, current.LocalPath) &&
			!domain.PathWithin(duplicate.LocalPath, current.LocalPath) &&
			!domain.PathWithin(current.LocalPath, duplicate.LocalPath) {
			if err := s.removePayload(duplicate); err != nil {
				s.log.Warn().
					Err(err).
					Str("op", "install").
					Str("mod", current.ID).
					Str("duplicate", duplicate.ID).
					Msg("could not remove a duplicate payload")
			}
		}

		s.releaseArchive(ctx, duplicate)
	}

	return removed
}

// retireSupersededPayload removes the previous version's folder when retention
// says not to keep it. A path outside the storage root is never deleted.
func (s *ModService) retireSupersededPayload(
	ctx context.Context,
	previous, current *domain.Mod,
) {
	if previous == nil || current == nil ||
		previous.LocalPath == "" ||
		domain.PathsEqual(previous.LocalPath, current.LocalPath) ||
		s.keepOldVersions(ctx) {
		return
	}

	root, err := s.storageRoot()
	if err != nil || !domain.PathWithin(root, previous.LocalPath) {
		// Logging Err(nil) would print the warning as if nothing went wrong.
		event := s.log.Warn().
			Str("op", "install").
			Str("mod", current.ID).
			Str("old_path", previous.LocalPath)
		if err != nil {
			event = event.Err(err)
		}

		event.Msg("kept the superseded payload outside the storage root")

		return
	}

	if err := os.RemoveAll(previous.LocalPath); err != nil {
		s.log.Warn().
			Err(err).
			Str("op", "install").
			Str("mod", current.ID).
			Str("old_path", previous.LocalPath).
			Msg("could not remove the superseded payload")
		s.publish(Event{
			Type: EventLog, ModID: current.ID,
			Data: fmt.Sprintf("could not remove the old payload %q: %v", previous.LocalPath, err),
		})

		return
	}

	_ = platform.RemoveEmptyDir(filepath.Dir(previous.LocalPath))
}

// manifestIssues reports the payload problems worth showing in the mod table.
// Only the closest manifest is read; a second one is the issue to name.
func manifestIssues(dir string) []string {
	location, ok := manifestpkg.Locate(dir)
	if !ok || len(location.Others) == 0 {
		return nil
	}

	return []string{domain.IssueMultipleManifests}
}

// place records an unpacked payload: it stamps where the mod lives, writes the
// inventory, enables the mod when it can, and runs the post-install hooks.
// Install and InstallArchiveFromShare differ only in how the archive arrived;
// sharing this tail keeps index order, enable semantics and hook timing from
// drifting apart between them.
func (s *ModService) place(
	ctx context.Context,
	installed *domain.Mod,
	sourceID, target, hash string,
	files []domain.ModFile,
	existing *domain.Mod,
	opts InstallOptions,
) error {
	start := time.Now()

	// Captured before the new inventory replaces it, so a failed deploy can put
	// the previous record back exactly as it was.
	var (
		previousFiles []domain.ModFile
		loadErr       error
	)

	if existing != nil {
		previousFiles, loadErr = s.deps.Index.GetFilesByMod(ctx, existing.ID)
		if loadErr != nil {
			return appErrors.Wrap(loadErr, appErrors.ErrCodeInstallFailed,
				"read the file inventory of the installed mod %q", userLabel(existing))
		}
	}

	// Only mods deployed to the mods folder get a folder name; game root mods do
	// not appear in mod_load_order.txt.
	if installed.InstallMode != domain.InstallModeGameRoot {
		installed.ModFolderName = primaryModFolderName(files)
	}

	now := s.now()
	installed.LocalPath = target
	installed.Hash = hash
	installed.Issues = manifestIssues(target)
	installed.InstalledAt = now

	installed.UpdatedAt = now
	if existing != nil {
		installed.InstalledAt = existing.InstalledAt
		if installed.InstalledAt.IsZero() {
			installed.InstalledAt = now
		}

		installed.Priority = existing.Priority
	}

	if opts.Enable != nil {
		installed.Enabled = *opts.Enable
	} else {
		// Enabled stays false until the deploy below proves the game folder is there;
		// claiming otherwise would show the user a mod the game cannot load.
		installed.Enabled = false
	}

	// mod_files.mod_id is a foreign key onto mods.id, so the row has to be
	// written before its files — the other order fails on every install, and a
	// fake index does not enforce the constraint, so no test would catch it.
	if err := s.deps.Index.Save(ctx, installed); err != nil {
		return appErrors.Wrap(
			err,
			appErrors.ErrCodeInstallFailed,
			"record mod %q",
			installed.ID,
		)
	}

	if err := s.deps.Index.SaveFiles(ctx, installed.ID, files); err != nil {
		s.rollbackPlace(ctx, installed, existing, previousFiles, target)

		return appErrors.Wrap(err, appErrors.ErrCodeInstallFailed,
			"record the file inventory of mod %q", userLabel(installed))
	}

	wantEnabled := opts.Enable != nil && *opts.Enable
	if opts.Enable == nil {
		if _, err := s.modsPath(ctx); err == nil {
			wantEnabled = true
		}
	}

	var placeErr error

	if wantEnabled {
		placeErr = s.enableLocked(ctx, installed, true)
	}

	if placeErr != nil {
		s.rollbackPlace(ctx, installed, existing, previousFiles, target)

		return placeErr
	}

	if !opts.suppressInstallEvents {
		s.publish(Event{
			Type:     EventModInstallCompleted,
			ModID:    installed.ID,
			ModName:  installed.Name,
			SourceID: sourceID,
			Data: installEventData{
				Version: installed.Version,
				Path:    target,
				Files:   len(files),
				Enabled: installed.Enabled,
			},
		})
	}

	s.log.Info().
		Str("op", "install").
		Str("source", sourceID).
		Str("mod", installed.ID).
		Str("version", installed.Version).
		Int("files", len(files)).
		Bool("enabled", installed.Enabled).
		Dur("duration", time.Since(start)).
		Msg("mod installed")
	s.runHooksAdvisory(ctx, domain.PhasePostInstall, installed)

	return nil
}

// rollbackPlace undoes a saved install whose enable or deploy failed. Without
// it a transient failure leaves a record pointing at a payload the game never
// got, and a retry answers "already installed".
func (s *ModService) rollbackPlace(
	ctx context.Context,
	installed, existing *domain.Mod,
	previousFiles []domain.ModFile,
	target string,
) {
	rollback := func(op string, err error) {
		if err != nil {
			s.log.Warn().
				Err(err).
				Str("op", "install-rollback").
				Str("rollback_op", op).
				Str("mod", installed.ID).
				Msg("could not finish rolling back a failed install")
		}
	}

	s.releaseArchive(ctx, installed)

	if existing == nil {
		rollback("undeploy", s.undeploy(ctx, installed))
		rollback("delete record", s.deps.Index.Delete(ctx, installed.ID))
		rollback("remove payload", os.RemoveAll(target))

		return
	}

	// The payload of the failed attempt never became the installed version.
	if !domain.PathsEqual(existing.LocalPath, target) {
		rollback("remove payload", os.RemoveAll(target))
	}

	// A replacement file gets its own record, so the failed one must not survive
	// beside the restored record.
	if installed.ID != existing.ID {
		rollback("delete failed record", s.deps.Index.Delete(ctx, installed.ID))
	}

	rollback("restore record", s.deps.Index.Save(ctx, existing))
	rollback("restore inventory", s.deps.Index.SaveFiles(ctx, existing.ID, previousFiles))

	// Deploying may have replaced the game-folder copy before the save failed, so
	// put the version the record names back.
	if existing.Enabled && s.deps.Deployer != nil {
		if _, err := s.deployPayload(ctx, existing); err != nil {
			rollback("redeploy previous version", err)
		}
	}

	rollback("sync load order", s.syncLoadOrderFile(ctx))
}

// InstallArchiveFromShare places a mod from a local archive that a share
// delivered. The payload has already named the mod and put the bytes on disk, so
// this skips the source lookup and the download cache; the archive's hash is
// recorded as the mod's hash because it is the only provenance the install has.
func (s *ModService) InstallArchiveFromShare(
	ctx context.Context,
	mod *domain.Mod,
	archivePath string,
	opts InstallOptions,
) (*domain.Mod, error) {
	installed, err := s.installSharedArchive(ctx, mod, archivePath, opts)
	if err != nil {
		return nil, err
	}

	s.enforceInstalledConflicts(ctx, installed)

	return installed, nil
}

func (s *ModService) installSharedArchive(
	ctx context.Context,
	mod *domain.Mod,
	archivePath string,
	opts InstallOptions,
) (*domain.Mod, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if mod == nil {
		return nil, appErrors.New(appErrors.ErrCodeInvalidArgument, "no mod to install")
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	installed := mod.Clone()

	installed.ID = strings.TrimSpace(installed.ID)
	if installed.ID == "" {
		return nil, appErrors.New(
			appErrors.ErrCodeInvalidMod,
			"a shared mod needs an id",
		)
	}

	// A share carries the game it was made for; a caller that left it blank
	// means the game that is active right now.
	if strings.TrimSpace(installed.GameID) == "" {
		gameID, err := s.activeGameID()
		if err != nil {
			return nil, err
		}

		installed.GameID = gameID
	}

	release, err := s.ops.acquire(ctx, installed.ID)
	if err != nil {
		return nil, err
	}

	defer release()

	existing, err := s.deps.Index.GetByID(ctx, installed.ID)
	switch {
	case err == nil && !opts.Force:
		return nil, appErrors.New(appErrors.ErrCodeModAlreadyExists,
			"mod %q is already installed", userLabel(existing))
	case err != nil && appErrors.CodeOf(err) != appErrors.ErrCodeModNotFound:
		return nil, err
	}

	root, err := s.storageRoot()
	if err != nil {
		return nil, err
	}

	target := domain.ModStoragePath(root, installed.GameID, installed.ID, installed.Version)

	s.publish(Event{
		Type: EventModInstallStarted, ModID: installed.ID, ModName: installed.Name,
		SourceID: installed.SourceID,
		Data:     installEventData{Version: installed.Version, Path: target},
	})

	if err := s.runHooks(ctx, domain.PhasePreInstall, installed); err != nil {
		return nil, err
	}

	// The archive is local already, so there is no download left to hash: the
	// digest is taken over the file that was just verified against the payload.
	hash, err := fileHash(archivePath)
	if err != nil {
		return nil, appErrors.Wrap(err, appErrors.ErrCodeInstallFailed,
			"hash the shared archive %q", archivePath)
	}

	files, err := s.unpack(ctx, archivePath, target)
	if err != nil {
		return nil, err
	}

	if err := s.place(
		ctx, installed, installed.SourceID, target, hash, files, existing, opts,
	); err != nil {
		return nil, err
	}

	return installed, nil
}

// ReinstallMod reinstalls a mod over an existing installation, keeping the
// installed timestamp and load priority.
func (s *ModService) ReinstallMod(
	ctx context.Context,
	sourceID, modID string,
	opts InstallOptions,
) (*domain.Mod, error) {
	opts.Force = true
	return s.Install(ctx, sourceID, modID, opts)
}

// installEventData is the payload attached to install lifecycle events.
type installEventData struct {
	Version    string `json:"version"`
	Path       string `json:"path"`
	PreviousID string `json:"previous_id,omitempty"`
	Files      int    `json:"files,omitempty"`
	Enabled    bool   `json:"enabled"`
}

// fetchArchive asks the cache for the payload and returns both the archive path
// and the cache key that identifies it, so a later uninstall can purge it.
func (s *ModService) fetchArchive(ctx context.Context, mod *domain.Mod) (string, string, error) {
	key, err := CacheKey(mod)
	if err != nil {
		return "", "", err
	}

	if s.deps.Cache == nil {
		return "", "", appErrors.New(appErrors.ErrCodeCacheMiss,
			"no download cache is configured, cannot fetch mod %q", userLabel(mod))
	}

	path, err := s.deps.Cache.GetOrDownload(ctx, mod)
	if err != nil {
		return "", "", err
	}

	if strings.TrimSpace(path) == "" {
		return "", "", appErrors.New(appErrors.ErrCodeDownloadFailed,
			"cache returned no archive for mod %q", userLabel(mod))
	}

	return path, key, nil
}

// discardArchive drops the cached blob after a successful extraction.
func (s *ModService) discardArchive(ctx context.Context, mod *domain.Mod, key string) {
	if s.deps.Cache == nil || key == "" {
		return
	}

	if err := s.deps.Cache.Remove(ctx, key); err != nil {
		// Deferred cleanup failure: the install already succeeded, so only the log receives it.
		s.log.Warn().
			Err(err).
			Str("op", "cache-purge").
			Str("mod", modLabel(mod)).
			Str("key", key).
			Msg("could not purge the cached archive")
		s.publish(
			Event{
				Type:  EventLog,
				ModID: modLabel(mod),
				Data:  fmt.Sprintf("purge cache %s: %v", key, err),
			},
		)
	}
}

// releaseArchive drops the cache reference an installed mod holds. The blob
// stays on disk until a prune reclaims it, which keeps an offline reinstall
// possible.
func (s *ModService) releaseArchive(ctx context.Context, mod *domain.Mod) {
	if s.deps.Cache == nil {
		return
	}

	key := cacheKeyFor(mod)
	if key == "" {
		return
	}

	if err := s.deps.Cache.Release(ctx, key); err != nil {
		// The reference only gates pruning; a miss means a purge already ran.
		s.log.Debug().
			Err(err).
			Str("op", "cache-release").
			Str("mod", modLabel(mod)).
			Str("key", key).
			Msg("could not release the cached archive")
	}
}

// unpack extracts the archive into destDir and returns the inventory to record.
//
// Extraction goes into a staging directory first and is moved into place only
// once it has succeeded: a half-extracted mod in the live folder would look
// installed to the game, and re-installing over it would compound the damage.
func (s *ModService) unpack(
	ctx context.Context,
	archive, destDir string,
) ([]domain.ModFile, error) {
	if s.deps.Extractor == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeInvalidArgument,
			"no archive extractor is configured",
		)
	}

	parent := filepath.Dir(destDir)
	if err := platform.MkdirAll(parent); err != nil {
		return nil, appErrors.Wrap(
			err,
			appErrors.ErrCodeInstallFailed,
			"create the storage folder %q",
			parent,
		)
	}

	staging, err := os.MkdirTemp(parent, ".staging-")
	if err != nil {
		return nil, appErrors.Wrap(
			err,
			appErrors.ErrCodeInstallFailed,
			"create a staging folder in %q",
			parent,
		)
	}
	// Cleanup covers every failure path below; a successful rename makes the
	// staging path disappear and RemoveAll then finds nothing.
	defer func() { _ = os.RemoveAll(staging) }()

	result, err := s.deps.Extractor.Extract(ctx, archive, staging)
	if err != nil {
		return nil, appErrors.Wrap(
			err,
			appErrors.ErrCodeInstallFailed,
			"extract mod archive %q",
			archive,
		)
	}

	// Swap the staged payload in without deleting the previous one first: the old
	// folder moves to a backup, the new one moves into place, and only then is the
	// backup removed. A failed rename after a delete would leave the mod empty.
	backup := destDir + ".old"
	_ = os.RemoveAll(backup)

	if err := os.Rename(destDir, backup); err != nil && !os.IsNotExist(err) {
		return nil, appErrors.Wrap(
			err,
			appErrors.ErrCodeInstallFailed,
			"move the old payload at %q aside",
			destDir,
		)
	}

	if err := os.Rename(staging, destDir); err != nil {
		_ = os.Rename(backup, destDir)

		return nil, appErrors.Wrap(
			err,
			appErrors.ErrCodeInstallFailed,
			"move the payload into %q",
			destDir,
		)
	}

	_ = os.RemoveAll(backup)

	files := make([]domain.ModFile, 0, len(result.Files))
	for _, f := range result.Files {
		rel := strings.TrimSpace(f.RelPath)
		if rel == "" || platform.IsManifestName(rel) {
			// Manifests live in the payload folder for the manager's own use;
			// recording them would make undeployment try to remove something the
			// deployer never created.
			continue
		}

		f.ModID = ""
		f.StoredPath = filepath.Join(destDir, filepath.FromSlash(rel))
		files = append(files, f)
	}

	sort.Slice(files, func(i, j int) bool { return files[i].RelPath < files[j].RelPath })

	return files, nil
}

// EnableMod deploys a mod's files into the game folder and marks it enabled.
// A mod that is already enabled is still redeployed: that is what heals a
// deleted or half-created set of links.
func (s *ModService) EnableMod(ctx context.Context, modID string) error {
	mod, err := s.enableRecord(ctx, modID)
	if err != nil {
		return err
	}

	// The lock is released, so disabling a conflicting mod below cannot deadlock
	// with a concurrent enable of the other side.
	s.enforceBlockingConflicts(ctx, mod.GameID, mod.ID)

	return nil
}

// enforceInstalledConflicts applies blocking-conflict rules once a mod is on
// disk. It runs after the install released its locks, so the disable it may
// issue cannot deadlock against a concurrent install of the other side.
func (s *ModService) enforceInstalledConflicts(ctx context.Context, mod *domain.Mod) {
	if mod == nil || !mod.Enabled {
		return
	}

	s.enforceBlockingConflicts(ctx, mod.GameID, mod.ID)
}

// enableRecord enables one mod and returns the record as stored. The caller
// enforces conflicts after this returns, when the per-mod lock is free.
func (s *ModService) enableRecord(ctx context.Context, modID string) (*domain.Mod, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	modID = strings.TrimSpace(modID)
	if modID == "" {
		return nil, appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	if _, external := externalFolder(modID); external {
		return nil, appErrors.New(appErrors.ErrCodeInvalidArgument,
			"external mods cannot be enabled by the manager")
	}

	release, err := s.ops.acquire(ctx, modID)
	if err != nil {
		return nil, err
	}
	defer release()

	mod, err := s.deps.Index.GetByID(ctx, modID)
	if err != nil {
		return nil, err
	}

	if blockers := s.enableBlockers(ctx, mod); len(blockers) > 0 {
		return nil, appErrors.New(appErrors.ErrCodeModBlocked,
			"mod %q cannot be enabled: %s", userLabel(mod), blockers[0].Details)
	}

	if err := s.enableLocked(ctx, mod, true); err != nil {
		return nil, err
	}

	return mod, nil
}

// hasLoadOrderFile reports whether enabling a known mod means editing the load
// order file rather than deploying its files.
func (s *ModService) hasLoadOrderFile() bool {
	_, ok := s.loadOrderName()

	return ok
}

// enableLocked performs the enable while the caller already holds the mod's
// operation lock. deploy is false for games whose load order file is the only
// switch: the user's files stay untouched.
func (s *ModService) enableLocked(ctx context.Context, mod *domain.Mod, deploy bool) error {
	if strings.TrimSpace(mod.LocalPath) == "" {
		return appErrors.New(appErrors.ErrCodeInvalidMod,
			"mod %q has no payload folder; reinstall it", userLabel(mod))
	}

	if !platform.IsDir(platform.RealFS(), mod.LocalPath) {
		return appErrors.New(appErrors.ErrCodeInvalidMod,
			"the payload folder of mod %q is gone; reinstall it", userLabel(mod))
	}

	// PreEnable hooks see the mod as it is about to become: still disabled.
	pre := mod.Clone()

	pre.Enabled = false
	if err := s.runHooks(ctx, domain.PhasePreEnable, pre); err != nil {
		return err
	}

	dst := ""

	if deploy {
		var err error

		dst, err = s.deployPayload(ctx, mod)
		if err != nil {
			return err
		}
	} else if _, err := s.modsPath(ctx); err != nil {
		// A game with no mods folder cannot read a load order file, so there is
		// nowhere to record the change.
		return err
	}

	mod.Enabled = true

	mod.UpdatedAt = s.now()
	if err := s.deps.Index.Save(ctx, mod); err != nil {
		return appErrors.Wrap(err, appErrors.ErrCodeConfigIO, "mark mod %q enabled", userLabel(mod))
	}

	if err := s.syncLoadOrderFile(ctx); err != nil {
		return appErrors.Wrap(err, appErrors.ErrCodeConfigIO, "sync load order file after enable")
	}

	s.publish(Event{
		Type: EventModEnabled, ModID: mod.ID, ModName: mod.Name, SourceID: mod.SourceID,
		Data: installEventData{Version: mod.Version, Path: mod.LocalPath, Enabled: true},
	})

	logEvent := s.log.Debug().
		Str("op", "enable").
		Str("mod", mod.ID).
		Str("version", mod.Version)
	if dst != "" {
		logEvent = logEvent.Str("path", dst)
	}

	logEvent.Msg("mod enabled")
	s.runHooksAdvisory(ctx, domain.PhasePostEnable, mod)

	return nil
}

// deployPayload places a mod's payload in the game folder and returns that path.
func (s *ModService) deployPayload(ctx context.Context, mod *domain.Mod) (string, error) {
	dst, err := s.deploymentPath(ctx, mod)
	if err != nil {
		return "", err
	}

	if s.deps.Deployer == nil {
		return "", appErrors.New(appErrors.ErrCodeInvalidArgument, "no file deployer is configured")
	}

	if err := s.deps.Deployer.DeployAs(mod.LocalPath, dst, s.installMethod()); err != nil {
		return "", appErrors.Wrap(err, appErrors.ErrCodeInstallFailed,
			"deploy mod %q into %q", userLabel(mod), dst)
	}

	return dst, nil
}

// DisableMod removes a mod's files from the game folder and marks it disabled.
// The payload stays in manager storage: disabling is cheap and reversible, and a
// toggle should not delete a user's files behind their back.
func (s *ModService) DisableMod(ctx context.Context, modID string) error {
	if err := checkInitialized(s); err != nil {
		return err
	}

	if err := s.precheck(ctx); err != nil {
		return err
	}

	modID = strings.TrimSpace(modID)
	if modID == "" {
		return appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	if _, external := externalFolder(modID); external {
		return appErrors.New(appErrors.ErrCodeInvalidArgument,
			"external mods cannot be disabled by the manager")
	}

	release, err := s.ops.acquire(ctx, modID)
	if err != nil {
		return err
	}
	defer release()

	mod, err := s.deps.Index.GetByID(ctx, modID)
	if err != nil {
		return err
	}

	pre := mod.Clone()

	pre.Enabled = true
	if err := s.runHooks(ctx, domain.PhasePreDisable, pre); err != nil {
		return err
	}
	// A game that is not configured cannot hold the links, so failing here would
	// make a disable impossible on a machine where the game was never set up.
	if err := s.undeploy(ctx, mod); err != nil {
		return err
	}

	mod.Enabled = false

	mod.UpdatedAt = s.now()
	if err := s.deps.Index.Save(ctx, mod); err != nil {
		return appErrors.Wrap(
			err, appErrors.ErrCodeConfigIO, "mark mod %q disabled", userLabel(mod),
		)
	}

	if err := s.syncLoadOrderFile(ctx); err != nil {
		return appErrors.Wrap(err, appErrors.ErrCodeConfigIO, "sync load order file after disable")
	}

	s.publish(Event{
		Type: EventModDisabled, ModID: mod.ID, ModName: mod.Name, SourceID: mod.SourceID,
		Data: installEventData{Version: mod.Version, Path: mod.LocalPath},
	})
	s.log.Debug().
		Str("op", "disable").
		Str("mod", mod.ID).
		Str("version", mod.Version).
		Msg("mod disabled")
	s.runHooksAdvisory(ctx, domain.PhasePostDisable, mod)

	return nil
}

// undeploy removes the mod's entries from the game folder. A missing game folder
// is not an error, but a deployer that fails is: the mod would otherwise stay in
// the game while the manager believes it is gone.
func (s *ModService) undeploy(ctx context.Context, mod *domain.Mod) error {
	dst, err := s.deploymentPath(ctx, mod)
	if err != nil {
		return nil
	}

	return s.undeployAt(ctx, mod, dst)
}

// undeployAt removes a mod's top-level entries from a known deployment folder.
func (s *ModService) undeployAt(ctx context.Context, mod *domain.Mod, dst string) error {
	if s.deps.Deployer == nil {
		return appErrors.New(appErrors.ErrCodeInvalidArgument, "no file deployer is configured")
	}

	files, err := s.deps.Index.GetFilesByMod(ctx, mod.ID)
	if err != nil {
		return err
	}

	if _, err := s.deps.Deployer.UndeployEntries(dst, topLevelNames(files)); err != nil {
		return appErrors.Wrap(err, appErrors.ErrCodeUninstallFailed,
			"remove the deployed files of mod %q", userLabel(mod))
	}

	return nil
}

// UninstallMod removes a mod's payload, its record and (optionally) its
// archive.
func (s *ModService) UninstallMod(ctx context.Context, modID string) error {
	return s.Uninstall(ctx, modID, UninstallOptions{})
}

// Uninstall is UninstallMod with explicit options.
func (s *ModService) Uninstall(ctx context.Context, modID string, opts UninstallOptions) error {
	if err := checkInitialized(s); err != nil {
		return err
	}

	if err := s.precheck(ctx); err != nil {
		return err
	}

	modID = strings.TrimSpace(modID)
	if modID == "" {
		return appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	release, err := s.ops.acquire(ctx, modID)
	if err != nil {
		return err
	}
	defer release()

	if folder, external := externalFolder(modID); external {
		return s.uninstallExternalLocked(ctx, folder, opts)
	}

	mod, err := s.deps.Index.GetByID(ctx, modID)
	if err != nil {
		return err
	}

	s.publish(Event{
		Type: EventModUninstallStarted, ModID: mod.ID, ModName: mod.Name, SourceID: mod.SourceID,
	})
	// PostUninstall still gets a hook context: the mod is still known, it is
	// just about to stop being.
	if err := s.runHooks(ctx, domain.PhasePreUninstall, mod); err != nil {
		return err
	}

	if err := s.undeploy(ctx, mod); err != nil {
		return err
	}

	if err := s.deps.Index.Delete(ctx, mod.ID); err != nil {
		return appErrors.Wrap(
			err,
			appErrors.ErrCodeUninstallFailed,
			"delete the record of mod %q",
			modLabel(mod),
		)
	}

	// Publish as soon as the index no longer knows the mod: a later cleanup
	// failure must not leave a dead row in the UI.
	s.publish(Event{
		Type: EventModUninstallCompleted, ModID: mod.ID, ModName: mod.Name, SourceID: mod.SourceID,
	})
	s.log.Info().
		Str("op", "uninstall").
		Str("mod", mod.ID).
		Str("version", mod.Version).
		Str("source", mod.SourceID).
		Bool("purged_cache", opts.PurgeCache).
		Msg("mod uninstalled")

	if err := s.removePayload(mod); err != nil {
		return err
	}

	if opts.PurgeCache {
		s.discardArchive(ctx, mod, cacheKeyFor(mod))
	} else {
		s.releaseArchive(ctx, mod)
	}

	if err := s.syncLoadOrderFile(ctx); err != nil {
		return appErrors.Wrap(
			err,
			appErrors.ErrCodeConfigIO,
			"sync load order file after uninstall",
		)
	}

	s.runHooksAdvisory(ctx, domain.PhasePostUninstall, mod)

	return nil
}

// DeleteAllMods removes every managed mod for every game, including payloads and
// index records. Deployed files are removed where the game's installation is
// known; a game that is not installed has none to remove.
func (s *ModService) DeleteAllMods(ctx context.Context) error {
	if err := checkInitialized(s); err != nil {
		return err
	}

	if err := s.precheck(ctx); err != nil {
		return err
	}

	mods, err := s.deps.Index.List(ctx)
	if err != nil {
		return err
	}

	activeGame, err := s.activeGameID()
	if err != nil {
		return err
	}

	// The locator only exposes the active game's install, so resolve the other
	// games' folders before deleting their rows.
	installsByGame := make(map[string]domain.GameInstallation)

	if s.deps.Locator != nil {
		installs, scanErr := s.deps.Locator.Installations(ctx)
		if scanErr != nil {
			s.log.Warn().
				Err(scanErr).
				Str("op", "delete-all-mods").
				Msg("could not resolve other game installations")
		}

		for _, install := range installs {
			if _, ok := installsByGame[install.GameID]; !ok {
				installsByGame[install.GameID] = install
			}
		}
	}

	var firstErr error

	for i := range mods {
		mod := &mods[i]

		// Undeploy every mods-folder mod before deleting its row, including a
		// disabled one, so no link survives the record. A game-root mod that is
		// disabled never occupies the folder, and removing its names could delete
		// unrelated game files.
		if mod.Enabled || mod.InstallMode != domain.InstallModeGameRoot {
			switch {
			case mod.GameID == activeGame || mod.GameID == "":
				if err := s.undeploy(ctx, mod); err != nil && firstErr == nil {
					firstErr = err
				}
			case installsByGame[mod.GameID].Path != "":
				install := installsByGame[mod.GameID]

				dst := install.ModsPath
				if mod.InstallMode == domain.InstallModeGameRoot {
					dst = install.Path
				}

				if dst != "" {
					if err := s.undeployAt(ctx, mod, dst); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			}
		}

		if err := s.deps.Index.Delete(ctx, mod.ID); err != nil && firstErr == nil {
			firstErr = appErrors.Wrap(
				err,
				appErrors.ErrCodeUninstallFailed,
				"delete the record of mod %q",
				modLabel(mod),
			)
		}

		if err := s.removePayload(mod); err != nil && firstErr == nil {
			firstErr = err
		}

		s.releaseArchive(ctx, mod)
	}

	if err := s.syncLoadOrderFile(ctx); err != nil && firstErr == nil {
		firstErr = appErrors.Wrap(err, appErrors.ErrCodeConfigIO,
			"sync load order file after deleting all mods")
	}

	s.log.Info().
		Str("op", "delete-all-mods").
		Int("mods", len(mods)).
		Msg("deleted all managed mods")

	return firstErr
}

// removePayload deletes the mod's version folder and any now-empty parent. The
// folder is only removed when it is really inside the configured storage root:
// LocalPath comes from the database, and a database edited by hand could point
// anywhere.
func (s *ModService) removePayload(mod *domain.Mod) error {
	payload := strings.TrimSpace(mod.LocalPath)
	if payload == "" {
		return nil
	}

	root, err := s.storageRoot()
	if err != nil {
		// Without a root there is nothing to prove containment against, so the
		// safest reading of "I do not know where storage is" is "delete nothing".
		s.publish(Event{
			Type: EventLog, ModID: modLabel(mod),
			Data: fmt.Sprintf("kept payload %q: storage root is unknown", payload),
		})

		return nil
	}

	if !domain.PathWithin(root, payload) {
		s.publish(Event{
			Type: EventLog, ModID: modLabel(mod),
			Data: fmt.Sprintf("kept payload %q: outside the storage root %q", payload, root),
		})

		return nil
	}

	if err := os.RemoveAll(payload); err != nil {
		return appErrors.Wrap(err, appErrors.ErrCodeUninstallFailed,
			"remove the payload folder %q of mod %q", payload, userLabel(mod))
	}

	_ = platform.RemoveEmptyDir(filepath.Dir(payload))

	return nil
}

// cacheKeyFor recomputes the cache key of a stored mod. The key is derived, not
// stored, so a mod whose SourceData was stripped yields no key — not worth an
// error on an uninstall.
func cacheKeyFor(mod *domain.Mod) string {
	key, err := CacheKey(mod)
	if err != nil {
		return ""
	}

	return key
}

// topLevelNames reduces a file inventory to the names that actually appear in
// the game folder. The deployer creates one entry per top-level entry of the
// payload folder, so "textures/hud.dds" becomes a single "textures" entry;
// full relative paths would match nothing and leave the mod deployed after an
// uninstall.
func topLevelNames(files []domain.ModFile) []string {
	seen := make(map[string]bool, len(files))

	out := make([]string, 0, len(files))
	for _, f := range files {
		rel := strings.ReplaceAll(strings.TrimSpace(f.RelPath), "\\", "/")
		if rel == "" {
			continue
		}

		name := rel
		if i := strings.IndexByte(rel, '/'); i >= 0 {
			name = rel[:i]
		}

		switch name {
		case "", ".", "..":
			continue
		}

		if strings.ContainsRune(name, filepath.Separator) || seen[name] {
			continue
		}

		seen[name] = true
		out = append(out, name)
	}

	return out
}

// primaryModFolderName returns the top-level directory a mod deployed to the
// mods folder should be listed under, or "" for a flat archive.
func primaryModFolderName(files []domain.ModFile) string {
	names := topLevelNames(files)
	if len(names) == 0 {
		return ""
	}
	// A name is a directory when the inventory carries an empty entry for it or
	// when other files' paths start with it.
	fileMap := make(map[string]domain.ModFile, len(files))
	for _, f := range files {
		fileMap[f.RelPath] = f
	}
	// The first such name wins, so a mod with a stray root file still names the
	// folder the game sees.
	for _, name := range names {
		if f, ok := fileMap[name]; ok && f.SizeBytes == 0 && f.Checksum == "" {
			return name
		}

		prefix := name + "/"
		for _, f := range files {
			if strings.HasPrefix(f.RelPath, prefix) {
				return name
			}
		}
	}

	return ""
}

// GetModHooks returns the hooks recorded for a mod.
func (s *ModService) GetModHooks(ctx context.Context, modID string) (domain.ModHooks, error) {
	mod, err := s.GetMod(ctx, modID)
	if err != nil {
		return domain.ModHooks{}, err
	}

	return mod.Hooks.Clone(), nil
}

// UpdateModHooks replaces the hooks recorded for a mod. It does not take the
// mod's operation lock because the mod's files are untouched: it changes what
// will run next time, not what is deployed now.
func (s *ModService) UpdateModHooks(
	ctx context.Context,
	modID string,
	hooks domain.ModHooks,
) error {
	if err := checkInitialized(s); err != nil {
		return err
	}

	if err := s.precheck(ctx); err != nil {
		return err
	}

	modID = strings.TrimSpace(modID)
	if modID == "" {
		return appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	for _, phase := range domain.HookPhases() {
		for i, script := range hooks.For(phase) {
			// i+1: hooks are numbered from one for the user editing the mod.
			if err := s.validateHook(script, phase, i+1); err != nil {
				return err
			}
		}
	}

	mod, err := s.deps.Index.GetByID(ctx, modID)
	if err != nil {
		return err
	}

	mod.Hooks = hooks.Clone()

	mod.UpdatedAt = s.now()
	if err := s.deps.Index.Save(ctx, mod); err != nil {
		return appErrors.Wrap(
			err,
			appErrors.ErrCodeConfigIO,
			"record the hooks of mod %q",
			modLabel(mod),
		)
	}

	s.log.Info().
		Str("op", "hooks").
		Str("mod", mod.ID).
		Msg("mod hooks updated")

	return nil
}

// ReorderMods stores an explicit load order. It validates the set against the
// index first so a typo cannot silently drop a mod from the order.
func (s *ModService) ReorderMods(ctx context.Context, modIDs []string) error {
	if err := checkInitialized(s); err != nil {
		return err
	}

	if err := s.precheck(ctx); err != nil {
		return err
	}

	ordered := make([]string, 0, len(modIDs))

	seen := make(map[string]bool, len(modIDs))
	for _, raw := range modIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}

		if seen[id] {
			return appErrors.New(
				appErrors.ErrCodeInvalidArgument,
				"mod %q appears twice in the load order",
				id,
			)
		}

		seen[id] = true
		ordered = append(ordered, id)
	}

	gameID, err := s.activeGameID()
	if err != nil {
		return err
	}

	if s.hasLoadOrderFile() {
		if err := s.reorderFile(ctx, gameID, ordered); err != nil {
			return err
		}

		s.log.Info().
			Str("op", "reorder").
			Str("game", gameID).
			Int("entries", len(ordered)).
			Msg("load order updated")

		return nil
	}

	if err := s.deps.Index.SetLoadOrderForGame(ctx, gameID, ordered); err != nil {
		return err
	}

	if err := s.syncLoadOrderFile(ctx); err != nil {
		return appErrors.Wrap(err, appErrors.ErrCodeConfigIO, "sync load order file")
	}

	s.log.Info().
		Str("op", "reorder").
		Str("game", gameID).
		Int("entries", len(ordered)).
		Msg("load order updated")

	return nil
}

// LoadOrder returns the active game's explicit load order, or nil when none
// was ever set.
func (s *ModService) LoadOrder(ctx context.Context) ([]string, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	gameID, err := s.activeGameID()
	if err != nil {
		return nil, err
	}

	if s.hasLoadOrderFile() {
		return s.loadOrderFromFile(ctx, gameID)
	}

	return s.deps.Index.LoadOrderByGame(ctx, gameID)
}

// ModPath returns the payload folder of an installed mod.
func (s *ModService) ModPath(ctx context.Context, modID string) (string, error) {
	mod, err := s.GetMod(ctx, modID)
	if err != nil {
		return "", err
	}

	return mod.LocalPath, nil
}

// RelinkMod recreates the mod's links in the game folder without changing its
// enabled state. It is the repair action for a broken or retargeted set of
// links.
func (s *ModService) RelinkMod(ctx context.Context, modID string) ([]string, error) {
	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	modID = strings.TrimSpace(modID)
	if modID == "" {
		return nil, appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	release, err := s.ops.acquire(ctx, modID)
	if err != nil {
		return nil, err
	}
	defer release()

	mod, err := s.deps.Index.GetByID(ctx, modID)
	if err != nil {
		return nil, err
	}

	if s.deps.Deployer == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeInvalidArgument,
			"no file deployer is configured",
		)
	}

	dst, err := s.deploymentPath(ctx, mod)
	if err != nil {
		return nil, err
	}

	repaired, err := s.deps.Deployer.Repair(mod.LocalPath, dst)
	if err != nil {
		return nil, appErrors.Wrap(err, appErrors.ErrCodeInstallFailed,
			"repair the links of mod %q", userLabel(mod))
	}

	s.log.Info().
		Str("op", "relink").
		Str("mod", mod.ID).
		Int("repaired", len(repaired)).
		Msg("mod links repaired")

	return repaired, nil
}

// SymlinkStatus reports the state of every mod's entries in the game folder. A
// mod whose game folder cannot be resolved still appears with an empty map: the
// caller wants all of its mods, and "no game folder" differs from "no links".
func (s *ModService) SymlinkStatus(ctx context.Context) ([]ModLinkStatus, error) {
	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	gameID, err := s.activeGameID()
	if err != nil {
		return nil, err
	}

	mods, err := s.deps.Index.ListByGame(ctx, gameID)
	if err != nil {
		return nil, err
	}

	var (
		modsFolder string
		gameRoot   string
	)

	if install, err := s.gameInstall(ctx); err == nil {
		modsFolder, _ = s.modsPathFor(install)
		gameRoot = filepath.Dir(modsFolder)
	}

	out := make([]ModLinkStatus, 0, len(mods))
	for i := range mods {
		mod := mods[i]

		status := ModLinkStatus{ModID: mod.ID}
		if s.deps.Deployer == nil {
			out = append(out, status)
			continue
		}
		// A game-root mod is deployed beside the mods folder, so that is the
		// folder its links are checked in.
		var folder string
		if mod.InstallMode == domain.InstallModeGameRoot {
			folder = gameRoot
		} else {
			folder = modsFolder
		}

		if folder != "" {
			entries, _, err := s.deps.Deployer.VerifyFolder(folder)
			if err == nil && len(entries) > 0 {
				owned := s.ownedEntries(ctx, mod, entries)
				if len(owned) > 0 {
					status.Entries = owned
					for _, state := range owned {
						if state.NeedsRepair() {
							status.Damaged++
						}
					}
				}
			}
		}

		out = append(out, status)
	}

	return out, nil
}

// ownedEntries narrows a folder-wide link report down to the entries this mod
// owns, judged by which top-level names its inventory says it deployed.
func (s *ModService) ownedEntries(
	ctx context.Context,
	mod domain.Mod,
	all map[string]platform.LinkState,
) map[string]platform.LinkState {
	files, err := s.deps.Index.GetFilesByMod(ctx, mod.ID)
	if err != nil {
		return nil
	}

	out := make(map[string]platform.LinkState)

	for _, name := range topLevelNames(files) {
		if state, ok := all[name]; ok {
			out[name] = state
		}
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

// RefreshMods repairs the links of every enabled mod and disables any mod whose
// payload has disappeared from under it. Disabling, not deleting is
// deliberate: a payload the user moved should not cost them the mod's identity,
// hooks or load order, and re-installing is one command away.
func (s *ModService) RefreshMods(ctx context.Context) error {
	if err := checkInitialized(s); err != nil {
		return err
	}

	if err := s.precheck(ctx); err != nil {
		return err
	}

	gameID, err := s.activeGameID()
	if err != nil {
		return err
	}

	mods, err := s.deps.Index.ListByGame(ctx, gameID)
	if err != nil {
		return err
	}

	for i := range mods {
		if err := ctx.Err(); err != nil {
			return canceledError(err)
		}

		mod := mods[i]
		if !platform.IsDir(platform.RealFS(), mod.LocalPath) {
			// The mod is still listed, so this is a state the user has to know about, and
			// refresh can run unattended — the log line is worth what the event costs.
			s.log.Warn().
				Str("op", "refresh").
				Str("mod", mod.ID).
				Str("missing_path", mod.LocalPath).
				Bool("enabled", mod.Enabled).
				Msg("mod payload is missing")

			if mod.Enabled {
				if err := s.DisableMod(ctx, mod.ID); err != nil {
					return err
				}

				s.publish(Event{
					Type: EventLog, ModID: mod.ID, SourceID: mod.SourceID,
					Data: fmt.Sprintf("disabled: payload %q is missing", mod.LocalPath),
				})
			}

			continue
		}

		// Issues come from the payload, so a refresh re-derives them.
		if issues := manifestIssues(mod.LocalPath); !slices.Equal(issues, mod.Issues) {
			mod.Issues = issues
			if err := s.deps.Index.Save(ctx, &mod); err != nil {
				return err
			}
		}

		if !mod.Enabled || s.deps.Deployer == nil {
			continue
		}

		dst, err := s.deploymentPath(ctx, &mod)
		if err != nil {
			// If the game folder isn't configured, skip this mod but continue
			// with the rest, not failing the whole sweep.
			continue
		}

		if _, err := s.deps.Deployer.Repair(mod.LocalPath, dst); err != nil {
			return appErrors.Wrap(err, appErrors.ErrCodeInstallFailed,
				"refresh the links of mod %q", userLabel(&mod))
		}
	}

	s.log.Info().
		Str("op", "refresh").
		Str("game", gameID).
		Int("entries", len(mods)).
		Msg("refreshed mods")

	return nil
}

// CheckModUpdates asks every installed mod's source what the latest version is.
// One source being unreachable or wrong about one mod does not fail the sweep:
// that mod is then simply reported as having no known update, which is what the
// UI would have shown had the request never been made.
func (s *ModService) CheckModUpdates(ctx context.Context) ([]domain.ModUpdateInfo, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	gameID, err := s.activeGameID()
	if err != nil {
		return nil, err
	}

	mods, err := s.deps.Index.ListByGame(ctx, gameID)
	if err != nil {
		return nil, err
	}

	start := time.Now()

	s.log.Debug().
		Str("op", "update-check").
		Str("game", gameID).
		Int("mods", len(mods)).
		Msg("checking mod updates")

	out := make([]domain.ModUpdateInfo, 0, len(mods))
	updates := 0

	for i := range mods {
		if err := ctx.Err(); err != nil {
			return nil, canceledError(err)
		}

		info := s.updateInfoFor(ctx, mods[i])
		if info.Available {
			updates++
		}

		out = append(out, info)
	}

	s.log.Debug().
		Str("op", "update-check").
		Str("game", gameID).
		Int("updates", updates).
		Dur("duration", time.Since(start)).
		Msg("mod updates checked")

	return out, nil
}

// CheckModUpdate asks one installed mod's source what the latest version is.
func (s *ModService) CheckModUpdate(
	ctx context.Context,
	modID string,
) (*domain.ModUpdateInfo, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	modID = strings.TrimSpace(modID)
	if modID == "" {
		return nil, appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	mod, err := s.deps.Index.GetByID(ctx, modID)
	if err != nil {
		return nil, err
	}

	info := s.updateInfoFor(ctx, *mod)

	return &info, nil
}

// updateInfoFor builds the update record for one mod, tolerating every failure
// mode of the lookup.
func (s *ModService) updateInfoFor(ctx context.Context, mod domain.Mod) domain.ModUpdateInfo {
	info := domain.ModUpdateInfo{
		ModID:        mod.ID,
		LocalVersion: mod.Version,
		SourceID:     mod.SourceID,
	}

	remote, err := s.remoteMod(ctx, mod)
	if err != nil || remote == nil {
		return info
	}

	info.RemoteVersion = remote.Version
	info.ReleaseNotes = remote.Description
	info.DownloadURL = DownloadLocation(remote)

	switch domain.CompareVersions(remote.Version, mod.Version) {
	case 1:
		info.Available = true
	case -1:
		info.RemoteOlder = true
	}

	return info
}

// remoteMod fetches a mod's current listing from the source it came from.
func (s *ModService) remoteMod(ctx context.Context, mod domain.Mod) (*domain.Mod, error) {
	if s.deps.Sources == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeSourceUnavailable,
			"no source registry is configured",
		)
	}

	src, err := s.deps.Sources.Get(ctx, mod.SourceID)
	if err != nil {
		return nil, err
	}

	if src == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeSourceNotFound,
			"source %q is not registered",
			mod.SourceID,
		)
	}

	// An installed id names the file it came from. A newer release may live in
	// another file on the same mod page, so prefer the source's page-wide lookup.
	if finder, ok := src.(ModLatestFinder); ok {
		return finder.LatestMod(ctx, &mod)
	}

	return src.GetMod(ctx, mod.ID)
}

// ApplyUpdate reinstalls a mod from its source and removes the old payload once
// the new one is in place. The replacement keeps the installed timestamp and
// load priority, and it adopts the id of the file it downloaded; a failure
// leaves the old payload and record untouched.
func (s *ModService) ApplyUpdate(ctx context.Context, modID string) (*domain.Mod, error) {
	if err := checkInitialized(s); err != nil {
		return nil, err
	}

	if err := s.precheck(ctx); err != nil {
		return nil, err
	}

	modID = strings.TrimSpace(modID)
	if modID == "" {
		return nil, appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	if err := s.beginUpdate(modID); err != nil {
		return nil, err
	}
	defer s.endUpdate(modID)
	// Everything below runs under a context CancelUpdate can abort, so a cancel
	// lands during the download or the extraction, not after them.
	ctx = s.updateContext(ctx, modID)

	// No per-mod lock here: Install takes it below, and taking it twice for the
	// same id would deadlock, since the lock is a token the holder must return.
	mod, err := s.deps.Index.GetByID(ctx, modID)
	if err != nil {
		return nil, err
	}

	if mod.SourceID == "" {
		return nil, appErrors.New(appErrors.ErrCodeInvalidMod,
			"mod %q has no source recorded, cannot update it", userLabel(mod))
	}

	remote, err := s.remoteMod(ctx, *mod)
	if err != nil {
		return nil, err
	}

	if remote == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeModNotFound,
			"source %q no longer has mod %q",
			mod.SourceID,
			mod.ID,
		)
	}

	if domain.CompareVersions(remote.Version, mod.Version) <= 0 {
		// Already current. Reporting the installed mod keeps the caller from
		// having to special-case "nothing to do".
		return mod, nil
	}

	wasEnabled := mod.Enabled
	start := time.Now()

	s.log.Info().
		Str("op", "update").
		Str("mod", mod.ID).
		Str("source", mod.SourceID).
		Str("from_version", mod.Version).
		Str("to_version", remote.Version).
		Msg("updating mod")

	s.publish(Event{
		Type: EventModUpdateStarted, ModID: mod.ID, ModName: mod.Name, SourceID: mod.SourceID,
		Data: installEventData{Version: remote.Version},
	})

	// The enable state is restored from the record, not assumed, so a failed
	// update does not leave the mod half-written. Calling DisableMod instead
	// would deadlock: it would take the operation lock the install below holds.
	opts := InstallOptions{Force: true, Enable: &wasEnabled, suppressInstallEvents: true}

	// The resolved remote is the newest version the check just found. Passing it
	// through keeps the update from re-reading the old file and finding itself.
	updated, err := s.installRemote(ctx, mod.SourceID, remote, opts)
	if err != nil {
		return nil, err
	}

	s.enforceInstalledConflicts(ctx, updated)

	s.publish(Event{
		Type:     EventModUpdateCompleted,
		ModID:    updated.ID,
		ModName:  updated.Name,
		SourceID: updated.SourceID,
		Data: installEventData{
			Version:    updated.Version,
			Path:       updated.LocalPath,
			Enabled:    updated.Enabled,
			PreviousID: mod.ID,
		},
	})
	s.publish(Event{
		Type: EventModUpdated, ModID: updated.ID, ModName: updated.Name, SourceID: updated.SourceID,
		Data: installEventData{Version: updated.Version},
	})
	s.log.Info().
		Str("op", "update").
		Str("mod", updated.ID).
		Str("source", updated.SourceID).
		Str("version", updated.Version).
		Str("path", updated.LocalPath).
		Dur("duration", time.Since(start)).
		Msg("mod updated")

	return updated, nil
}

// UpdateMod is ApplyUpdate for callers that do not want the resulting mod back.
func (s *ModService) UpdateMod(ctx context.Context, modID string) error {
	_, err := s.ApplyUpdate(ctx, modID)
	return err
}

// keepOldVersions reports whether the previous version's payload should be kept
// after an update; a retention of zero days is the user saying otherwise.
func (s *ModService) keepOldVersions(_ context.Context) bool {
	if s.deps.Config == nil {
		return true
	}

	cfg, err := s.deps.Config.Load()
	if err != nil || cfg == nil {
		return true
	}

	return cfg.Storage.BackupRetentionDays != 0
}

// beginUpdate registers an in-flight update so CancelUpdate can reach it.
func (s *ModService) beginUpdate(modID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.active[modID]; ok {
		return appErrors.New(appErrors.ErrCodeInvalidArgument,
			"an update of mod %q is already running", modID)
	}

	s.active[modID] = &updateRun{}

	return nil
}

// updateContext derives the context the update runs under, wiring it to the
// registry entry CancelUpdate cancels.
func (s *ModService) updateContext(ctx context.Context, modID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	run := s.active[modID]
	if run == nil {
		return ctx
	}

	run.ctx, run.cancel = context.WithCancel(ctx)
	if run.cancelled {
		// A cancel that landed a moment ago would otherwise be silently dropped.
		run.cancel()
	}

	return run.ctx
}

// endUpdate clears the registration. The cancel is always called so the
// detached context does not leak its timer.
func (s *ModService) endUpdate(modID string) {
	s.mu.Lock()
	run := s.active[modID]
	delete(s.active, modID)
	s.mu.Unlock()

	if run == nil {
		return
	}

	if run.cancel != nil {
		run.cancel()
	}

	if run.done != nil {
		close(run.done)
	}
}

// CancelUpdate cancels an in-flight update of modID. Cancelling an update that
// is not running is not an error: the caller wanted it to stop, and it is
// stopped.
func (s *ModService) CancelUpdate(ctx context.Context, modID string) error {
	if s == nil {
		return appErrors.New(appErrors.ErrCodeInvalidArgument, "mod service is not initialised")
	}

	if err := s.precheck(ctx); err != nil {
		return err
	}

	modID = strings.TrimSpace(modID)
	if modID == "" {
		return appErrors.New(appErrors.ErrCodeInvalidArgument, "mod id is required")
	}

	s.mu.Lock()

	run := s.active[modID]
	if run == nil {
		s.mu.Unlock()
		return nil
	}

	if run.cancel == nil {
		// The update has registered but has not wired its context yet. Record
		// the request; updateContext honours it as soon as it runs.
		run.cancelled = true
		s.mu.Unlock()

		return nil
	}

	cancel := run.cancel
	s.mu.Unlock()
	cancel()
	s.log.Info().Str("op", "update-cancel").Str("mod", modID).Msg("update canceled")

	return nil
}

// storageRoot resolves the folder that holds mod payloads.
func (s *ModService) storageRoot() (string, error) {
	raw := strings.TrimSpace(s.deps.StoragePath)
	if raw == "" {
		if s.deps.Config == nil {
			return "", appErrors.New(
				appErrors.ErrCodeNoStoragePath,
				"no configuration store is wired",
			)
		}

		cfg, err := s.deps.Config.Load()
		if err != nil {
			return "", appErrors.Wrap(err, appErrors.ErrCodeConfigIO, "load the configuration")
		}

		raw = strings.TrimSpace(cfg.Storage.Path)
		if raw == "" {
			dirs, err := platform.CurrentDirs()
			if err != nil {
				return "", appErrors.Wrap(
					err,
					appErrors.ErrCodeNoStoragePath,
					"resolve the default storage folder",
				)
			}

			raw = dirs.StorageRoot()
		}
	}

	if !filepath.IsAbs(raw) {
		return "", appErrors.New(appErrors.ErrCodeNoStoragePath,
			"the storage path %q must be absolute", raw)
	}

	return filepath.Clean(raw), nil
}

// activeGameID resolves the id of the game the service is currently operating
// for. A headless wiring (no locator) and a registry that knows no games both
// report the empty id — the legacy, not-yet-assigned scope.
func (s *ModService) activeGameID() (string, error) {
	if s.deps.Locator == nil {
		return "", nil
	}

	def, _, err := s.deps.Locator.Active()
	if err != nil {
		if appErrors.CodeOf(err) == appErrors.ErrCodeGameNotFound {
			return games.DefaultID(), nil
		}

		return "", err
	}

	return def.ID(), nil
}

// installMethod resolves how mods should reach the game folder: the per-game
// setting when the user set one, otherwise the game definition's preference,
// otherwise the platform default. A missing locator or unresolvable game is not
// an error — a headless service still has to deploy mods, and the platform
// default is the honest answer when nothing else is known.
func (s *ModService) installMethod() platform.DeployMode {
	preferred := ""

	if s.deps.Locator != nil {
		if def, settings, err := s.deps.Locator.Active(); err == nil {
			preferred = settings.InstallMethodOrDefault(def)
		}
	}

	return s.deps.Deployer.ModeFor(preferred)
}

// gameInstall resolves the game installation in use, tolerating a missing
// locator by reporting "no game".
func (s *ModService) gameInstall(ctx context.Context) (*domain.GameInstallation, error) {
	if s.deps.Locator == nil {
		return nil, appErrors.New(appErrors.ErrCodeGameNotFound, "no game locator is configured")
	}

	install, err := s.deps.Locator.Current(ctx)
	if err != nil {
		return nil, err
	}

	if install == nil {
		return nil, appErrors.New(
			appErrors.ErrCodeGameNotFound,
			"no game installation is configured",
		)
	}

	return install, nil
}

// modsPath resolves the game's mods folder.
func (s *ModService) modsPath(ctx context.Context) (string, error) {
	install, err := s.gameInstall(ctx)
	if err != nil {
		return "", err
	}

	return s.modsPathFor(install)
}

// modsPathFor resolves the mods folder of a known installation.
func (s *ModService) modsPathFor(install *domain.GameInstallation) (string, error) {
	if s.deps.Locator == nil {
		return "", appErrors.New(appErrors.ErrCodeGameNotFound, "no game locator is configured")
	}

	path, err := s.deps.Locator.GetModsPath(install)
	if err != nil {
		return "", err
	}

	path = strings.TrimSpace(path)
	if path == "" {
		return "", appErrors.New(
			appErrors.ErrCodeModsPathNotDir,
			"the mods folder is not configured",
		)
	}

	return path, nil
}

// gameRootPath resolves the game root folder (the parent of the mods folder).
func (s *ModService) gameRootPath(ctx context.Context) (string, error) {
	modsPath, err := s.modsPath(ctx)
	if err != nil {
		return "", err
	}

	return filepath.Dir(modsPath), nil
}

// deploymentPath returns the destination path for a mod based on its
// InstallMode. Mods with InstallModeGameRoot deploy to the game root;
// all others deploy to the mods folder.
func (s *ModService) deploymentPath(ctx context.Context, mod *domain.Mod) (string, error) {
	if mod.InstallMode == domain.InstallModeGameRoot {
		return s.gameRootPath(ctx)
	}

	return s.modsPath(ctx)
}

// syncLoadOrderFile writes the active game's load order to the file the game
// definition asks for, atomically. Only mods deployed to the mods folder with a
// non-empty ModFolderName are listed, and a definition that declares no load
// order file opts out entirely.
func (s *ModService) syncLoadOrderFile(ctx context.Context) error {
	gameID, err := s.activeGameID()
	if err != nil {
		return err
	}

	if loadOrderFile, ok := s.loadOrderName(); ok {
		return s.syncFileFromFolder(ctx, gameID, loadOrderFile)
	}

	loadOrderFile := defaultLoadOrderFile
	if def, ok := games.Get(gameID); ok {
		loadOrderFile = def.LoadOrderFile()
		if strings.TrimSpace(loadOrderFile) == "" {
			return nil
		}
	}

	modsFolder, err := s.modsPath(ctx)
	if err != nil {
		// Nothing to sync without a mods folder, and that is not an error: a user
		// who never set the game up should not see their operation fail here.
		return nil
	}

	loadOrder, err := s.deps.Index.LoadOrderByGame(ctx, gameID)
	if err != nil {
		return err
	}

	var lines []string

	seenFolders := map[string]bool{}

	for _, modID := range loadOrder {
		mod, err := s.deps.Index.GetByID(ctx, modID)
		if err != nil {
			// Skip mods that no longer exist in the index.
			continue
		}

		if !mod.Enabled || mod.InstallMode == domain.InstallModeGameRoot ||
			mod.ModFolderName == "" || seenFolders[mod.ModFolderName] {
			continue
		}

		seenFolders[mod.ModFolderName] = true
		lines = append(lines, mod.ModFolderName)
	}
	// Also include enabled mods that are not in the explicit load order,
	// falling back to their priority order.
	enabledMods, err := s.deps.Index.ListEnabledByGame(ctx, gameID)
	if err != nil {
		return err
	}

	explicitSet := make(map[string]bool, len(loadOrder))
	for _, id := range loadOrder {
		explicitSet[id] = true
	}
	// By priority, then by id so the order is stable.
	sort.SliceStable(enabledMods, func(i, j int) bool {
		if enabledMods[i].Priority != enabledMods[j].Priority {
			return enabledMods[i].Priority > enabledMods[j].Priority
		}

		return enabledMods[i].ID < enabledMods[j].ID
	})

	for _, mod := range enabledMods {
		if explicitSet[mod.ID] || mod.InstallMode == domain.InstallModeGameRoot ||
			mod.ModFolderName == "" || seenFolders[mod.ModFolderName] {
			continue
		}

		seenFolders[mod.ModFolderName] = true
		lines = append(lines, mod.ModFolderName)
	}

	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}

	loadOrderPath := filepath.Join(modsFolder, loadOrderFile)

	return platform.AtomicWriteFile(loadOrderPath, []byte(content), 0o644)
}

// runHooks runs the scripts for a phase and treats any failure as fatal.
func (s *ModService) runHooks(ctx context.Context, phase domain.HookPhase, mod *domain.Mod) error {
	if s.deps.Hooks == nil || mod == nil {
		return nil
	}

	scripts := mod.Hooks.For(phase)
	if len(scripts) == 0 {
		return nil
	}

	if err := s.deps.Hooks.ExecutePhase(ctx, phase, mod.Hooks, mod); err != nil {
		return appErrors.Wrap(err, appErrors.ErrCodeHookFailed,
			"%s hook of mod %q failed", phase, userLabel(mod))
	}

	return nil
}

// runHooksAdvisory runs a Post* phase and reports failure as an event instead of
// returning it. See the package comment for why.
func (s *ModService) runHooksAdvisory(
	ctx context.Context,
	phase domain.HookPhase,
	mod *domain.Mod,
) {
	if s.deps.Hooks == nil || mod == nil {
		return
	}

	if len(mod.Hooks.For(phase)) == 0 {
		return
	}

	if err := s.deps.Hooks.ExecutePhase(ctx, phase, mod.Hooks, mod); err != nil {
		// Warn, not error: the operation itself succeeded and the user hears about it
		// through the event. A "failed" line beside a working install would send
		// them looking in the wrong place.
		s.log.Warn().
			Err(err).
			Str("op", "hook").
			Str("phase", string(phase)).
			Str("mod", mod.ID).
			Msg("advisory hook phase failed")
		s.publish(Event{
			Type: EventLog, ModID: mod.ID, SourceID: mod.SourceID,
			Data: fmt.Sprintf("%s hook of mod %q failed: %v", phase, userLabel(mod), err),
		})
	}
}

// validateHook checks one hook script before it is recorded, so a typo is
// reported at edit time instead of at the next enable. position is the 1-based
// index within its phase, the numbering the user editing the mod sees.
func (s *ModService) validateHook(
	script domain.HookScript,
	phase domain.HookPhase,
	position int,
) error {
	if !script.Language.Valid() {
		return appErrors.New(appErrors.ErrCodeHookInvalid,
			"%s hook %d has unknown language %q", phase, position, script.Language)
	}

	if strings.TrimSpace(script.Content) == "" {
		return appErrors.New(
			appErrors.ErrCodeHookInvalid,
			"%s hook %d has no script body",
			phase,
			position,
		)
	}

	if script.Timeout < 0 {
		return appErrors.New(appErrors.ErrCodeHookInvalid,
			"%s hook %d has a negative timeout (%d)", phase, position, script.Timeout)
	}

	for _, entry := range script.Env {
		if !strings.Contains(entry, "=") ||
			strings.TrimSpace(strings.SplitN(entry, "=", 2)[0]) == "" {
			return appErrors.New(appErrors.ErrCodeHookInvalid,
				"%s hook %d has a malformed environment entry %q", phase, position, entry)
		}
	}

	return nil
}

// precheck normalises a nil context and rejects a cancelled one before any
// work starts, so a cancelled caller never leaves a half-applied change.
func (s *ModService) precheck(ctx context.Context) error {
	if ctx == nil {
		return nil
	}

	if err := ctx.Err(); err != nil {
		return canceledError(err)
	}

	return nil
}

// publish forwards an event, tolerating a nil sink.
func (s *ModService) publish(e Event) {
	if s.deps.Events == nil {
		return
	}

	s.deps.Events.Publish(e)
}

// opTable serialises operations per mod id. A per-mod lock, not one
// service-wide mutex, because enabling two different mods is independent work
// while enabling and uninstalling the same mod at once is not. Each lock is a
// channel holding a single token — taking the token acquires, returning it
// releases — which is what makes "wait, unless the context is done" expressible
// without a goroutine per waiter.
type opTable struct {
	locks map[string]*opLock
	mu    sync.Mutex
}

// opLock is one mod's token channel.
type opLock struct {
	ch chan struct{}
}

func newOpTable() *opTable { return &opTable{locks: make(map[string]*opLock)} }

// acquire blocks until the mod's lock is free, or until ctx is done, and returns
// a release that is safe to call more than once so a deferred release next to an
// early return cannot corrupt the table. A nil context waits on the bare
// channel. Entries are never removed: a mod id touched once costs a map entry
// and a one-slot channel for the life of the process, whereas unlinking would
// race a waiter that already holds the pointer, which the releaser can no
// longer wake.
func (t *opTable) acquire(ctx context.Context, id string) (func(), error) {
	t.mu.Lock()
	if t.locks == nil {
		t.locks = make(map[string]*opLock)
	}

	lock := t.locks[id]
	if lock == nil {
		lock = &opLock{ch: make(chan struct{}, 1)}
		lock.ch <- struct{}{}

		t.locks[id] = lock
	}
	t.mu.Unlock()

	if ctx == nil {
		<-lock.ch
		return t.releaseFunc(lock), nil
	}

	select {
	case <-lock.ch:
		return t.releaseFunc(lock), nil
	case <-ctx.Done():
		return nil, canceledError(ctx.Err())
	}
}

// releaseFunc builds the idempotent release closure handed to the holder. The
// token goes back into a capacity-one channel, so a release with no waiter just
// leaves the lock free for the next acquirer.
func (t *opTable) releaseFunc(lock *opLock) func() {
	var once sync.Once

	return func() {
		once.Do(func() { lock.ch <- struct{}{} })
	}
}
