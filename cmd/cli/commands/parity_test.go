package commands

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ChocolateNao/darktide-mod-manager/internal/di"
	"github.com/ChocolateNao/darktide-mod-manager/internal/platform"
	"github.com/ChocolateNao/darktide-mod-manager/pkg/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModParityCommands(t *testing.T) {
	w := newWorkspace(t)
	w.makeGame(t)
	w.writeConfig(t)
	modID := w.writeModArchive(t, "Better UI", "1.2.0")

	g := newGolden(t, "mod-parity")
	g.run(w, "mod", "install", "local", modID)
	g.run(w, "mod", "files", modID)
	g.run(w, "mod", "files", modID, "--json")
	g.run(w, "mod", "files", "nothing-here")
	g.run(w, "mod", "load-order")
	g.run(w, "mod", "load-order", "--json")
	g.run(w, "mod", "order")
	g.run(w, "mod", "cancel-update", modID)
	g.run(w, "mod", "cancel-update", modID, "--json")
	g.run(w, "mod", "refresh")
	g.run(w, "mod", "refresh", "--json")
	g.want()
}

func TestHookParityCommands(t *testing.T) {
	w := newWorkspace(t)
	w.makeGame(t)
	w.writeConfig(t)
	modID := w.writeModArchive(t, "Better UI", "1.2.0")

	g := newGolden(t, "mod-hooks-parity")
	g.run(w, "mod", "install", "local", modID)
	g.run(w, "mod", "hooks", "phases")
	g.run(w, "mod", "hooks", "phases", "--json")
	g.run(w, "mod", "hooks", "types")
	g.run(w, "mod", "hooks", "types", "--json")
	g.run(w, "mod", "hooks", "validate", modID, "--content", "x = 1")
	g.run(w, "mod", "hooks", "validate", modID, "--content", "x = 1", "--json")
	g.run(w, "mod", "hooks", "validate", modID, "--type", "javascript", "--content", "1 + 1")
	g.run(w, "mod", "hooks", "validate", modID)
	g.run(w, "mod", "hooks", "validate", "nothing-here", "--content", "x")
	g.run(w, "mod", "hooks", "run", modID, "--content", "x = 1")
	g.run(w, "mod", "hooks", "run", modID, "--content", "x = 1", "--json")
	g.run(w, "mod", "hooks", "run", modID, "--type", "javascript", "--content", "1 + 1")
	g.run(w, "mod", "hooks", "run", modID, "--content", "not valid lua ???")
	g.run(
		w,
		"mod",
		"hooks",
		"add",
		modID,
		"--phase",
		"pre_enable",
		"--content",
		"x = 1",
		"--disabled",
	)
	g.run(w, "mod", "hooks", "list", modID)
	g.run(w, "mod", "hooks", "list", modID, "--json")
	g.want()
}

func TestSourceParityCommands(t *testing.T) {
	w := newWorkspace(t)
	w.makeGame(t)
	w.writeConfig(t)
	w.writeModArchive(t, "Better UI", "1.2.0")
	archive := filepath.Join(w.localDir, "Better UI 1.2.0.zip")
	empty := filepath.Join(w.root, "empty")
	require.NoError(t, os.MkdirAll(empty, 0o755))

	g := newGolden(t, "source-parity")
	g.run(w, "source", "show", "local")
	g.run(w, "source", "show", "local", "--json")
	g.run(w, "source", "show", "nosuchsource")
	g.run(w, "source", "mod", "local", "betterui")
	g.run(w, "source", "mod", "local", "betterui", "--json")
	g.run(w, "source", "mod", "local", "nothing")
	g.run(w, "source", "inspect", archive)
	g.run(w, "source", "inspect", archive, "--json")
	g.run(w, "source", "inspect", empty)
	g.run(w, "source", "inspect", filepath.Join(w.root, "missing"))
	g.want()
}

func TestShareAndLookupParityCommands(t *testing.T) {
	w := newWorkspace(t)
	w.writeConfig(t)

	g := newGolden(t, "parity-lookups")
	g.run(w, "share", "p2p", "stun")
	g.run(w, "share", "p2p", "stun", "--json")
	g.run(w, "share", "p2p", "session", "missing-offer")
	g.run(w, "share", "p2p", "session", "missing-offer", "--json")
	g.run(w, "share", "p2p", "validate", "missing-offer", "not-a-link")
	g.run(w, "share", "p2p", "discard", "missing-offer")
	g.run(w, "share", "p2p", "send", "missing-offer", "not-a-link")
	g.run(w, "share", "p2p", "await", "missing-offer")
	g.run(w, "share", "p2p", "await-rejection", "missing-offer")
	g.run(w, "mod", "source", "targets")
	g.run(w, "mod", "source", "targets", "--json")
	g.run(w, "actions", "show", "darktide:open_workshop")
	g.run(w, "actions", "show", "darktide:open_workshop", "--json")
	g.run(w, "actions", "show", "darktide:nope")
	g.run(w, "cache", "root")
	g.run(w, "cache", "root", "--json")
	g.want()
}

func TestConfigResetSelectively(t *testing.T) {
	w := newWorkspace(t)
	w.makeGame(t)
	w.writeConfig(t)
	modID := w.writeModArchive(t, "Better UI", "1.2.0")

	g := newGolden(t, "config-reset-selective")
	g.run(w, "mod", "install", "local", modID)
	g.run(w, "config", "reset", "--mod-data")
	g.run(w, "config", "reset", "--yes", "--mod-data")
	g.run(w, "mod", "list")
	g.run(w, "config", "get", "game.path")
	g.run(w, "config", "reset", "--yes", "--settings")
	g.run(w, "config", "get", "game.path")
	g.run(w, "config", "reset", "--yes")
	g.want()
}

func TestConfigKeysAndPathsAreAvailableToTheCLI(t *testing.T) {
	w := newWorkspace(t)
	w.writeConfig(t)

	var out, errOut strings.Builder

	code := RunContext(context.Background(), Env{Out: &out, Err: &errOut}, w.args("config", "keys"))
	require.Equal(t, ExitOK, code, "stderr: %s", errOut.String())

	for _, want := range []string{
		"sharing.p2p.stun_servers",
		"sharing.p2p.turn_relays",
		"sharing.p2p.expiry_days",
		"sharing.p2p.chunk_size_kb",
		"sharing.p2p.gather_timeout_seconds",
		"sharing.p2p.disable_multicast_dns",
		"sharing.p2p.disable_default_stun",
	} {
		assert.Contains(t, out.String(), want)
	}

	out.Reset()
	errOut.Reset()
	code = RunContext(
		context.Background(),
		Env{Out: &out, Err: &errOut},
		w.args("config", "paths", "--json"),
	)
	require.Equal(t, ExitOK, code, "stderr: %s", errOut.String())

	var got api.DefaultPaths
	require.NoError(t, json.Unmarshal([]byte(out.String()), &got))

	dirs, err := platform.CurrentDirs()
	require.NoError(t, err)
	assert.Equal(t, api.DefaultPaths{Storage: dirs.StorageRoot(), Cache: dirs.Cache}, got)

	env := Env{Out: &out, Err: &errOut, NewContainer: di.NewContainer}

	out.Reset()
	errOut.Reset()

	code = RunContext(context.Background(), env, w.args(
		"config", "set", "sharing.p2p.stun_servers", "stun:a,stun:b",
	))
	require.Equal(t, ExitOK, code, "stderr: %s", errOut.String())

	out.Reset()
	errOut.Reset()

	code = RunContext(context.Background(), env, w.args(
		"config", "get", "sharing.p2p.stun_servers",
	))
	require.Equal(t, ExitOK, code, "stderr: %s", errOut.String())
	assert.Equal(t, "stun:a,stun:b\n", out.String())

	out.Reset()
	errOut.Reset()

	code = RunContext(context.Background(), env, w.args("config", "path", "--json"))
	require.Equal(t, ExitOK, code, "stderr: %s", errOut.String())

	var pathView struct {
		Path string `json:"path"`
	}
	require.NoError(t, json.Unmarshal([]byte(out.String()), &pathView))
	assert.Equal(t, w.configPath, pathView.Path)
}

func TestLogRedactAndSettingsCommands(t *testing.T) {
	w := newWorkspace(t)
	w.writeConfig(t)
	logDir := filepath.Join(w.root, "logs")

	g := newGolden(t, "logs-parity")
	g.run(w, "--log-dir", logDir, "logs", "settings")
	g.run(w, "--log-dir", logDir, "logs", "settings", "--json")
	g.run(w, "--log-dir", logDir, "logs", "redact")
	g.run(w, "--log-dir", logDir, "logs", "redact", "secret_token", "api_key")
	g.run(w, "--log-dir", logDir, "logs", "redact")
	g.run(w, "--log-dir", logDir, "logs", "redact", "--json")
	g.run(w, "--log-dir", logDir, "logs", "redact", "--clear")
	g.run(w, "--log-dir", logDir, "logs", "redact")
	g.run(w, "--log-dir", logDir, "logs", "redact", "--clear", "secret_token")
	g.want()

	raw, err := os.ReadFile(w.configPath)
	require.NoError(t, err, "redaction test did not leave a readable config")

	var cfg api.Config
	require.NoError(t, json.Unmarshal(raw, &cfg))
	assert.Empty(t, cfg.Logging.Redact)
}
