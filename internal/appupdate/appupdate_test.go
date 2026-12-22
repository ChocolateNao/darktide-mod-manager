package appupdate

import (
	"context"
	"io"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/github"
)

func TestNormalizeVersion(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "release tag", in: "v1.2.3", want: "1.2.3"},
		{name: "already normalized", in: "1.2.3", want: "1.2.3"},
		{name: "dev fallback", in: "", want: "dev"},
		{name: "whitespace trimmed", in: "  v0.9.0 ", want: "0.9.0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeVersion(tt.in))
		})
	}
}

func TestGUIAssetMatcher(t *testing.T) {
	assets := []github.ReleaseAsset{
		{Name: "CHANGELOG.md"},
		{Name: "SHA256SUMS"},
		{Name: "dmm-cli-linux-amd64"},
		{Name: "dmm-cli-windows-amd64.exe"},
		{Name: "darktide-mod-manager-v1.2.3-macos-universal.dmg"},
		{Name: "darktide-mod-manager-v1.2.3-windows-amd64-installer.exe"},
		{Name: "darktide-mod-manager-v1.2.3-windows-amd64.exe"},
		{Name: "darktide-mod-manager-v1.2.3-linux-386"},
		{Name: "darktide-mod-manager-v1.2.3-darwin-universal.zip"},
		{Name: "darktide-mod-manager-v1.2.3-darwin-universal.zip.sig"},
	}
	tests := []struct {
		name     string
		platform string
		arch     string
		want     string
	}{
		{
			name:     "darwin arm64 uses universal zip",
			platform: "darwin",
			arch:     "arm64",
			want:     "darktide-mod-manager-v1.2.3-darwin-universal.zip",
		},
		{
			name:     "darwin amd64 uses universal zip",
			platform: "darwin",
			arch:     "amd64",
			want:     "darktide-mod-manager-v1.2.3-darwin-universal.zip",
		},
		{
			name:     "windows skips cli and installer",
			platform: "windows",
			arch:     "amd64",
			want:     "darktide-mod-manager-v1.2.3-windows-amd64.exe",
		},
		{
			name:     "linux skips cli and picks gui",
			platform: "linux",
			arch:     "386",
			want:     "darktide-mod-manager-v1.2.3-linux-386",
		},
		{name: "linux has no payload for amd64", platform: "linux", arch: "amd64", want: ""},
		{name: "unsupported platform", platform: "freebsd", arch: "amd64", want: ""},
		{name: "windows short arch does not match", platform: "windows", arch: "arm", want: ""},
		{name: "windows arm64 has no payload", platform: "windows", arch: "arm64", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idx := GUIAssetMatcher(
				updater.CheckRequest{Platform: tt.platform, Arch: tt.arch},
				assets,
			)
			got := ""

			if idx >= 0 {
				require.Less(t, idx, len(assets))
				got = assets[idx].Name
			}

			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCLIAssetMatcher(t *testing.T) {
	assets := []github.ReleaseAsset{
		{Name: "SHA256SUMS"},
		{Name: "darktide-mod-manager-v1.2.3-windows-amd64.exe"},
		{Name: "dmm-cli-linux-amd64"},
		{Name: "dmm-cli-linux-arm64"},
		{Name: "dmm-cli-darwin-amd64"},
		{Name: "dmm-cli-darwin-arm64"},
		{Name: "dmm-cli-windows-amd64.exe"},
		{Name: "dmm-cli-windows-amd64.exe.sig"},
	}
	tests := []struct {
		name     string
		platform string
		arch     string
		want     string
	}{
		{name: "linux amd64", platform: "linux", arch: "amd64", want: "dmm-cli-linux-amd64"},
		{name: "linux arm64", platform: "linux", arch: "arm64", want: "dmm-cli-linux-arm64"},
		{name: "darwin amd64", platform: "darwin", arch: "amd64", want: "dmm-cli-darwin-amd64"},
		{name: "darwin arm64", platform: "darwin", arch: "arm64", want: "dmm-cli-darwin-arm64"},
		{
			name:     "windows amd64",
			platform: "windows",
			arch:     "amd64",
			want:     "dmm-cli-windows-amd64.exe",
		},
		{name: "missing architecture", platform: "windows", arch: "arm64", want: ""},
		{name: "unsupported platform", platform: "freebsd", arch: "amd64", want: ""},
		{name: "empty platform", platform: "", arch: "amd64", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idx := CLIAssetMatcher(
				updater.CheckRequest{Platform: tt.platform, Arch: tt.arch},
				assets,
			)
			got := ""

			if idx >= 0 {
				require.Less(t, idx, len(assets))
				got = assets[idx].Name
			}

			assert.Equal(t, tt.want, got)
		})
	}
}

type stubProvider struct {
	release *updater.Release
	req     updater.CheckRequest
	calls   int
}

func (s *stubProvider) Name() string { return "stub" }

func (s *stubProvider) Check(
	_ context.Context,
	req updater.CheckRequest,
) (*updater.Release, error) {
	s.calls++
	s.req = req

	return s.release, nil
}

func (s *stubProvider) Download(
	context.Context,
	*updater.Release,
	io.Writer,
	func(int64, int64),
) error {
	return nil
}

func TestCLIUpdaterChecksWithNormalizedVersion(t *testing.T) {
	provider := &stubProvider{release: &updater.Release{Version: "2.0.0"}}
	client, err := newCLIUpdater("v1.2.3", provider)
	require.NoError(t, err)
	require.Equal(t, "1.2.3", client.CurrentVersion())

	release, err := client.Check(context.Background())
	require.NoError(t, err)
	require.Equal(t, "2.0.0", release.Version)
	require.Equal(t, 1, provider.calls)
	require.Equal(t, updater.CheckRequest{
		CurrentVersion: "1.2.3",
		Platform:       runtime.GOOS,
		Arch:           runtime.GOARCH,
	}, provider.req)
}

func TestCLIUpdaterReportsAlreadyUpToDate(t *testing.T) {
	provider := &stubProvider{}
	client, err := newCLIUpdater("1.2.3", provider)
	require.NoError(t, err)

	release, err := client.Check(context.Background())
	require.NoError(t, err)
	require.Nil(t, release)
}
