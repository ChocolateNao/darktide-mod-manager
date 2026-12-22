// Package appupdate holds the release-update rules shared by the GUI and the CLI.
package appupdate

import (
	"strings"

	"github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
)

const (
	// Repository is the GitHub repository release assets are published to.
	Repository = "ChocolateNao/darktide-mod-manager"
	// ChecksumAsset is the release asset holding the SHA-256 sums.
	ChecksumAsset = "SHA256SUMS"
)

// NormalizeVersion drops the release tag's leading v: the updater compares
// against SemVer-style versions without one.
func NormalizeVersion(version string) string {
	version = strings.TrimSpace(version)

	version = strings.TrimPrefix(version, "v")
	if version == "" {
		return "dev"
	}

	return version
}

// NewGitHubProvider builds the release provider for one asset matcher.
func NewGitHubProvider(matcher github.AssetMatcher) (*github.Provider, error) {
	return github.New(github.Config{
		Repository:    Repository,
		ChecksumAsset: ChecksumAsset,
		AssetMatcher:  matcher,
	})
}

// GUIAssetMatcher picks the desktop application update payload and ignores the
// CLI binaries and installers that share the release.
func GUIAssetMatcher(req updater.CheckRequest, assets []github.ReleaseAsset) int {
	platform := strings.ToLower(req.Platform)

	arch := strings.ToLower(req.Arch)
	for i, asset := range assets {
		name := strings.ToLower(asset.Name)
		if !strings.HasPrefix(name, "darktide-mod-manager-") {
			continue
		}

		if strings.HasSuffix(name, ".dmg") || strings.HasSuffix(name, ".sig") || strings.HasSuffix(name, ".asc") ||
			strings.Contains(name, "installer") || strings.Contains(name, "checksum") ||
			strings.Contains(name, "sha256sums") ||
			strings.HasSuffix(name, ".sha256") ||
			strings.HasSuffix(name, ".sums") {
			continue
		}

		if !matchesPlatform(name, platform) {
			continue
		}

		if !matchesArch(name, platform, arch) {
			continue
		}

		return i
	}

	return -1
}

// CLIAssetMatcher picks the standalone CLI binary for the running platform and
// architecture: dmm-cli-<platform>-<arch>[.exe].
func CLIAssetMatcher(req updater.CheckRequest, assets []github.ReleaseAsset) int {
	platform := strings.ToLower(strings.TrimSpace(req.Platform))

	arch := strings.ToLower(strings.TrimSpace(req.Arch))
	if platform == "" || arch == "" {
		return -1
	}

	want := "dmm-cli-" + platform + "-" + arch

	for i, asset := range assets {
		name := strings.ToLower(asset.Name)
		if strings.HasSuffix(name, ".sig") || strings.HasSuffix(name, ".asc") {
			continue
		}

		if name == want || name == want+".exe" {
			return i
		}
	}

	return -1
}

func matchesPlatform(name, platform string) bool {
	switch platform {
	case "darwin":
		return strings.Contains(name, "darwin") || strings.Contains(name, "macos")
	case "windows", "linux":
		return strings.Contains(name, platform)
	default:
		return false
	}
}

func matchesArch(name, platform, arch string) bool {
	if arch == "" {
		return true
	}

	if strings.Contains(name, arch) {
		return true
	}

	if platform == "darwin" && strings.Contains(name, "universal") {
		return true
	}

	switch arch {
	case "amd64":
		return strings.Contains(name, "x86_64") || strings.Contains(name, "x64")
	case "arm64":
		return strings.Contains(name, "aarch64")
	case "386":
		if strings.Contains(name, "x86_64") || strings.Contains(name, "x64") ||
			strings.Contains(name, "amd64") {
			return false
		}

		return strings.Contains(name, "i386") || strings.Contains(name, "ia32") ||
			strings.Contains(name, "x86")
	}

	return false
}

// CLIUpdater drives the Wails updater without a webview, for the command line.
type CLIUpdater struct {
	*updater.Updater
}

// NewCLI builds the updater for the CLI binary.
func NewCLI(currentVersion string) (*CLIUpdater, error) {
	provider, err := NewGitHubProvider(CLIAssetMatcher)
	if err != nil {
		return nil, err
	}

	return newCLIUpdater(currentVersion, provider)
}

func newCLIUpdater(currentVersion string, provider updater.Provider) (*CLIUpdater, error) {
	u := updater.New(&cliHost{})
	if err := u.Init(updater.Config{
		CurrentVersion: NormalizeVersion(currentVersion),
		Providers:      []updater.Provider{provider},
	}); err != nil {
		return nil, err
	}

	return &CLIUpdater{Updater: u}, nil
}

// cliHost satisfies updater.Host without opening a window or owning an event bus.
type cliHost struct{}

func (*cliHost) Emit(string, ...any) bool { return true }

func (*cliHost) OnEvent(string, func(any)) func() { return func() {} }

func (*cliHost) OpenWindow(updater.WindowOptions) updater.WindowHandle {
	return cliWindowHandle{}
}

// Quit is a no-op: the update command returns right after Restart, which lets
// this process exit so the helper can swap the binary.
func (*cliHost) Quit() {}

type cliWindowHandle struct{}

func (cliWindowHandle) EmitEvent(string, ...any) bool { return true }
func (cliWindowHandle) Show()                         {}
func (cliWindowHandle) Close()                        {}

var _ updater.Host = (*cliHost)(nil)
