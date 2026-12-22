package main

import (
	"context"
	"errors"
	"time"

	"github.com/ChocolateNao/darktide-mod-manager/internal/appupdate"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/api"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

const (
	appUpdateInterval   = 24 * time.Hour
	appUpdateFirstDelay = 30 * time.Second
)

func initAppUpdater(app *application.App) (*updater.Updater, error) {
	if app == nil {
		return nil, errors.New("application is nil")
	}

	provider, err := appupdate.NewGitHubProvider(appupdate.GUIAssetMatcher)
	if err != nil {
		return nil, err
	}

	if err := app.Updater.Init(updater.Config{
		CurrentVersion: appupdate.NormalizeVersion(api.Version),
		Providers:      []updater.Provider{provider},
	}); err != nil {
		return nil, err
	}

	return app.Updater, nil
}

// startAutoUpdate checks quietly on a timer and only opens the update window
// when a release exists; checking while up to date stays silent.
func startAutoUpdate(ctx context.Context, u *updater.Updater, onError func(error)) {
	if u == nil {
		return
	}

	go func() {
		first := time.NewTimer(appUpdateFirstDelay)
		defer first.Stop()

		select {
		case <-ctx.Done():
			return
		case <-first.C:
		}

		runAutoUpdateCheck(ctx, u, onError)

		ticker := time.NewTicker(appUpdateInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runAutoUpdateCheck(ctx, u, onError)
			}
		}
	}()
}

func runAutoUpdateCheck(ctx context.Context, u *updater.Updater, onError func(error)) {
	release, err := u.Check(ctx)
	if err != nil {
		if onError != nil && ctx.Err() == nil {
			onError(err)
		}

		return
	}

	if release == nil {
		return
	}

	if err := u.CheckAndInstall(ctx); err != nil && onError != nil && ctx.Err() == nil {
		onError(err)
	}
}
