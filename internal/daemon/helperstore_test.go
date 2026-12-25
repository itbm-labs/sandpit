package daemon

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// fakeHelperScript is a credential helper that gives one value for each
// key.
const fakeHelperScript = `#!/bin/sh
case "$1" in
get)
	in=$(cat)
	case "$in" in
	*'"kv/daemon-test"'*) printf '{"version":1,"value":"value-from-helper"}\n' ;;
	*) exit 2 ;;
	esac ;;
list) cat >/dev/null; printf '{"version":1,"keys":[{"key":"kv/daemon-test"}]}\n' ;;
version) printf '{"version":1,"name":"test","helper_version":"1.0"}\n' ;;
*) exit 4 ;;
esac
`

func TestHelperStore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake helper is a shell script")
	}
	p := paths.Paths{ConfigDir: t.TempDir()}
	if err := os.Mkdir(p.CredentialHelpersDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.CredentialHelpersDir(), credhelper.ProgramName("test")), []byte(fakeHelperScript), 0o700); err != nil {
		t.Fatal(err)
	}
	refs, err := secrets.LoadHelperRefs(p.SecretHelpersFile())
	if err != nil {
		t.Fatal(err)
	}
	if err := refs.Put(secrets.HelperRef{Scope: "global", Name: "github", Helper: "test", Key: "kv/daemon-test"}); err != nil {
		t.Fatal(err)
	}
	if err := refs.Put(secrets.HelperRef{Scope: "global", Name: "openai", Helper: "test", Key: "kv/missing"}); err != nil {
		t.Fatal(err)
	}

	var settings config.Settings
	base := secrets.NewMemory()
	if err := base.Set("global", "anthropic", []byte("sk-ant-plain")); err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(16)
	store, err := helperStore(base, p, func() config.Settings { return settings }, nil, nil, bus, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	// A daemon with no organisation policy allows each helper.
	v, err := store.Get("global", "github")
	if err != nil || string(v) != "value-from-helper" {
		t.Fatalf("helper secret: %q %v", v, err)
	}
	v, err = store.Get("global", "anthropic")
	if err != nil || string(v) != "sk-ant-plain" {
		t.Fatalf("plain secret: %q %v", v, err)
	}
	if _, err := store.Get("global", "openai"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("missing key: %v", err)
	}
	if hs := store.Helpers(t.Context()); len(hs) != 1 || hs[0].Name != "test" || hs[0].Version == "" {
		t.Fatalf("helpers %+v", hs)
	}

	// The settings give the folders of the helpers for each call.
	settings.CredentialHelpers.Dirs = []string{t.TempDir()}
	if hs := store.Helpers(t.Context()); len(hs) != 0 {
		t.Fatalf("helpers after the settings change: %+v", hs)
	}
}

func TestHelperStoreBadFile(t *testing.T) {
	p := paths.Paths{ConfigDir: t.TempDir()}
	if err := os.WriteFile(p.SecretHelpersFile(), []byte(`{"version":1,"refs":[{"key":"kv/secret-key"`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := helperStore(secrets.NewMemory(), p, func() config.Settings { return config.Settings{} }, nil, nil, nil, slog.New(slog.DiscardHandler))
	if err == nil {
		t.Fatal("no error for a file that is not valid")
	}
	if strings.Contains(err.Error(), "secret-key") {
		t.Errorf("the error has the key: %v", err)
	}
}
