package main

import (
	"context"
	"embed"
	"fmt"
	"os"

	"github.com/ChocolateNao/darktide-mod-manager/internal/appupdate"
	"github.com/ChocolateNao/darktide-mod-manager/internal/commands"
	"github.com/ChocolateNao/darktide-mod-manager/internal/di"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/api"
	"github.com/rs/zerolog"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

//go:embed all:frontend/dist
var assets embed.FS

// webviewEventName is the single Wails event channel the manager publishes on.
const webviewEventName = "mod-manager:event"

// filesDroppedEventName carries native window file drops to the drop overlay.
const filesDroppedEventName = "wails:files-dropped"

func main() {
	// The logger writes to standard error; it does not write to a file or the
	// webview: start-up diagnostics must be readable when the window never opens.
	logger := api.LoggerFunc(func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, format+"\n", args...)
	})

	container, err := di.NewContainer(context.Background(), di.Options{Logger: logger})
	if err != nil {
		fmt.Fprintf(os.Stderr, "darktide-mod-manager cannot start: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if err := container.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		}
	}()

	log := container.Logging.Logger()
	commandLogger := api.NewZerologLogger(log)

	cmdApp := commands.New(commands.Deps{
		Client:  container.Client,
		Logger:  commandLogger,
		Logging: container.Logging,
	})
	lc := &lifecycle{app: cmdApp, logger: log}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ns := notifications.New()

	app := application.New(application.Options{
		Name:        "Darktide Mod Manager",
		Description: "Mod manager for Warhammer 40,000: Darktide",
		Services: []application.Service{
			application.NewService(cmdApp.Mods),
			application.NewService(cmdApp.Sources),
			application.NewService(cmdApp.Game),
			application.NewService(cmdApp.Cache),
			application.NewService(cmdApp.Config),
			application.NewService(cmdApp.Logs),
			application.NewService(cmdApp.P2PShares),
			application.NewService(cmdApp.Actions),
			application.NewService(cmdApp.SourceLinks),
			application.NewService(cmdApp.Paths),
			application.NewService(ns),
			application.NewService(lc),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		OnShutdown: func() {
			cancel()
			cmdApp.Shutdown()
		},
	})

	cmdApp.Startup(ctx)
	forwardEvents(app, container.Client)

	win := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "Darktide Mod Manager",
		Width:            1280,
		Height:           800,
		MinWidth:         940,
		MinHeight:        600,
		BackgroundColour: application.NewRGB(27, 38, 54),
		EnableFileDrop:   true,
		URL:              "/",
	})

	win.OnWindowEvent(events.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		payload := map[string]any{
			"paths": event.Context().DroppedFiles(),
			"x":     0,
			"y":     0,
		}
		if details := event.Context().DropTargetDetails(); details != nil {
			payload["x"] = details.X
			payload["y"] = details.Y
		}

		app.Event.Emit(filesDroppedEventName, payload)
	})

	configuredUpdater, err := initAppUpdater(app)
	if err != nil {
		log.Warn().Err(err).Str("op", "app_updater_init").Msg("app updates unavailable")
	} else {
		lc.updater = configuredUpdater
		// Unstamped dev builds are not releases; only manual checks run.
		if appupdate.NormalizeVersion(api.Version) != "dev" {
			startAutoUpdate(ctx, configuredUpdater, func(err error) {
				log.Error().Err(err).Str("op", "app_update_check").Msg("app update check failed")
			})
		}
	}

	if err := app.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "darktide-mod-manager stopped: %v\n", err)
		os.Exit(1)
	}
}

// forwardEvents republishes every manager event into the webview under one name,
// so the frontend has a single listener and a single unsubscribe.
func forwardEvents(app *application.App, client *api.Client) {
	if app == nil || client == nil {
		return
	}

	client.Events().Subscribe(func(e api.Event) {
		app.Event.Emit(webviewEventName, e)
	})
}

// lifecycle is the part of the application the frontend needs that is not a
// command: the event and hook vocabulary it must know before it can draw, the
// cancel button that stops a download, and app update controls.
type lifecycle struct {
	app     *commands.App
	updater *updater.Updater
	logger  *zerolog.Logger
}

func (l *lifecycle) Version() string { return l.app.Version() }

// EventTypes lists the event names the frontend may subscribe to.
func (l *lifecycle) EventTypes() []string { return l.app.EventTypes() }

// HookTypes lists the hook script types the manager can run.
func (l *lifecycle) HookTypes() []string { return l.app.HookTypes() }

// HookPhases lists the lifecycle phases a hook can be attached to.
func (l *lifecycle) HookPhases() []string { return l.app.HookPhases() }

// SupportsHookType reports whether the manager can run a script of this type.
func (l *lifecycle) SupportsHookType(name string) bool {
	return l.app.SupportsHookType(name)
}

// HookTimeout reports how long a script may run, in milliseconds. That is the
// unit the frontend's setTimeout takes; converting in the browser would put a
// rounding step between the manager's decision and the timer.
func (l *lifecycle) HookTimeout(script api.HookScript, mod *api.Mod) (float64, error) {
	return l.app.HookTimeout(script, mod)
}

// ValidateHookScript checks a script before the user saves it, so the settings
// form can refuse a broken one without a round trip through a real hook run.
func (l *lifecycle) ValidateHookScript(script api.HookScript, mod *api.Mod) error {
	return l.app.ValidateHookScript(script, mod)
}

// RunHookScript executes one script under the same containment rules a real hook
// run uses. It is bound so a mod author can ask "does this work?" from the editor
// instead of installing the mod.
func (l *lifecycle) RunHookScript(script api.HookScript, mod *api.Mod) error {
	return l.app.RunHookScript(script, mod)
}

// CancelAll stops every operation in flight.
func (l *lifecycle) CancelAll() { l.app.CancelAll() }

// Stopped reports whether the application is shutting down.
func (l *lifecycle) Stopped() bool { return l.app.Stopped() }

// CheckForUpdates opens the updater flow, which checks GitHub Releases and,
// when a newer version exists, downloads, verifies and offers to restart.
func (l *lifecycle) CheckForUpdates() {
	if l.updater == nil {
		return
	}
	go func() {
		if err := l.updater.CheckAndInstall(context.Background()); err != nil {
			if l.logger != nil {
				l.logger.Error().Err(err).Str("op", "app_update_manual").Msg("app update failed")
				return
			}

			fmt.Fprintf(os.Stderr, "app update failed: %v\n", err)
		}
	}()
}
