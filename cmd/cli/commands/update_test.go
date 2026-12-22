package commands

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ChocolateNao/darktide-mod-manager/internal/di"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

type fakeSelfUpdater struct {
	checkErr     error
	downloadErr  error
	restartErr   error
	lastCheckCtx context.Context
	release      *updater.Release
	current      string
	downloads    int
	restarts     int
}

func (f *fakeSelfUpdater) CurrentVersion() string { return f.current }

func (f *fakeSelfUpdater) Check(ctx context.Context) (*updater.Release, error) {
	f.lastCheckCtx = ctx
	return f.release, f.checkErr
}

func (f *fakeSelfUpdater) DownloadAndInstall(context.Context) error {
	f.downloads++
	return f.downloadErr
}

func (f *fakeSelfUpdater) Restart(context.Context) error {
	f.restarts++
	return f.restartErr
}

func runUpdate(t *testing.T, fake *fakeSelfUpdater, args ...string) (int, string, string) {
	t.Helper()

	previous := newSelfUpdater
	newSelfUpdater = func(string) (selfUpdater, error) { return fake, nil }

	t.Cleanup(func() { newSelfUpdater = previous })

	var out, errOut strings.Builder

	code := RunContext(context.Background(), Env{
		Out: &out,
		Err: &errOut,
		NewContainer: func(context.Context, di.Options) (*di.Container, error) {
			t.Fatal("update built a container")
			return nil, nil
		},
	}, args)

	return code, out.String(), errOut.String()
}

func TestUpdateCheckReportsUpToDateWithoutBuildingContainer(t *testing.T) {
	fake := &fakeSelfUpdater{current: "1.2.3"}

	code, out, errOut := runUpdate(t, fake, "update", "--check")

	require.Equal(t, ExitOK, code, "stderr: %s", errOut)
	assert.Equal(t, "dmm 1.2.3 is up to date\n", out)
	assert.Equal(t, 0, fake.downloads)
	assert.Equal(t, 0, fake.restarts)
}

func TestUpdateCheckReportsAvailableUpdate(t *testing.T) {
	fake := &fakeSelfUpdater{
		current: "1.2.3",
		release: &updater.Release{
			Version:     "2.0.0",
			Name:        "Release 2.0.0",
			Notes:       "new things",
			PublishedAt: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC),
		},
	}

	code, out, errOut := runUpdate(t, fake, "update", "--check")

	require.Equal(t, ExitOK, code, "stderr: %s", errOut)
	assert.Equal(t, "update available: 2.0.0 (installed 1.2.3)\n", out)
	assert.Equal(t, 0, fake.downloads, "--check must not download")
	assert.Equal(t, 0, fake.restarts, "--check must not restart")
}

func TestUpdateCheckJSON(t *testing.T) {
	fake := &fakeSelfUpdater{
		current: "1.2.3",
		release: &updater.Release{
			Version:     "2.0.0",
			Name:        "Release 2.0.0",
			Notes:       "new things",
			PublishedAt: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC),
		},
	}

	code, out, errOut := runUpdate(t, fake, "update", "--check", "--json")

	require.Equal(t, ExitOK, code, "stderr: %s", errOut)
	assert.Contains(t, out, `"current_version": "1.2.3"`)
	assert.Contains(t, out, `"available": true`)
	assert.Contains(t, out, `"version": "2.0.0"`)
	assert.Equal(t, 0, fake.downloads)
}

func verifiedRelease(version string) *updater.Release {
	return &updater.Release{
		Version: version,
		Verification: &updater.Verification{
			DigestAlgo: "sha256",
			Digest:     []byte{1, 2, 3},
		},
	}
}

func TestUpdateDownloadsAndRestarts(t *testing.T) {
	fake := &fakeSelfUpdater{
		current: "1.2.3",
		release: verifiedRelease("2.0.0"),
	}

	code, out, errOut := runUpdate(t, fake, "update")

	require.Equal(t, ExitOK, code, "stderr: %s", errOut)
	assert.Equal(t, "updated to 2.0.0; restarting dmm\n", out)
	assert.Equal(t, 1, fake.downloads)
	assert.Equal(t, 1, fake.restarts)
}

func TestUpdateRefusesAnUnverifiedRelease(t *testing.T) {
	fake := &fakeSelfUpdater{
		current: "1.2.3",
		release: &updater.Release{Version: "2.0.0"},
	}

	code, _, errOut := runUpdate(t, fake, "update")

	require.Equal(t, ExitError, code)
	assert.Contains(t, errOut, "no SHA-256 checksum")
	assert.Equal(t, 0, fake.downloads, "must not download an unverified release")
	assert.Equal(t, 0, fake.restarts)
}

func TestUpdateStopsWhenDownloadFails(t *testing.T) {
	fake := &fakeSelfUpdater{
		current:     "1.2.3",
		release:     verifiedRelease("2.0.0"),
		downloadErr: errors.New("download broken"),
	}

	code, _, errOut := runUpdate(t, fake, "update")

	require.Equal(t, ExitError, code)
	assert.Contains(t, errOut, "download broken")
	assert.Equal(t, 0, fake.restarts, "must not restart after a failed download")
}

func TestRequireReleaseChecksum(t *testing.T) {
	tests := []struct {
		release *updater.Release
		name    string
		wantErr bool
	}{
		{name: "nil release", release: nil, wantErr: true},
		{name: "missing verification", release: &updater.Release{Version: "2.0.0"}, wantErr: true},
		{
			name: "missing digest",
			release: &updater.Release{Version: "2.0.0", Verification: &updater.Verification{
				DigestAlgo: "sha256",
			}},
			wantErr: true,
		},
		{
			name: "wrong algorithm",
			release: &updater.Release{Version: "2.0.0", Verification: &updater.Verification{
				DigestAlgo: "sha512",
				Digest:     []byte{1},
			}},
			wantErr: true,
		},
		{
			name:    "sha256 digest",
			release: verifiedRelease("2.0.0"),
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := requireReleaseChecksum(tt.release)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
		})
	}
}

func TestUpdateReportsCheckFailure(t *testing.T) {
	fake := &fakeSelfUpdater{current: "1.2.3", checkErr: errors.New("network down")}

	code, out, errOut := runUpdate(t, fake, "update", "--check")

	require.Equal(t, ExitError, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "network down")
}
