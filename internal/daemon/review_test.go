package daemon

import (
	"context"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/config"
)

// The daemon stops on SIGTERM and on SIGINT, with no error.
func TestStopSignals(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			useFileSecrets(t)
			p := testPaths(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- Run(ctx, Options{Paths: p, LogLevel: "debug"}) }()
			deadline := time.Now().Add(30 * time.Second)
			for !healthy(p.Socket()) {
				select {
				case err := <-done:
					t.Fatalf("the daemon stopped at start: %v", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("the daemon does not answer")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the daemon does not stop on the signal")
			}
			b, _ := os.ReadFile(p.DaemonLog())
			if !strings.Contains(string(b), `"stop signal"`) || !strings.Contains(string(b), sig.String()) {
				t.Fatalf("log:\n%s", b)
			}
			if _, err := os.Stat(p.Socket()); !os.IsNotExist(err) {
				t.Fatalf("socket after the stop: %v", err)
			}
		})
	}
}

// A reload that changes decision_hooks or network.upstream_ca_file says in
// the log that these keys need a restart.
func TestSIGHUPRestartKeys(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	stop := startDaemon(t, p)
	settings := "decision_hooks:\n  - exec: /usr/local/bin/company-check\n"
	if err := os.WriteFile(p.SettingsFile(), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(p.DaemonLog())
		if strings.Contains(string(b), "decision_hooks apply only after a restart") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no restart message:\n%s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestChangedRestartKeys(t *testing.T) {
	a := config.Defaults()
	if keys := changedRestartKeys(a, a); len(keys) != 0 {
		t.Fatalf("keys %v", keys)
	}
	b := a
	b.DecisionHooks = []config.DecisionHook{{URL: "https://opa.example.com/v1/data/sandpit"}}
	b.Network.UpstreamCAFile = "/etc/ssl/company.pem"
	b.Approvals.Enabled = !a.Approvals.Enabled
	if keys := changedRestartKeys(a, b); !slices.Equal(keys, []string{"decision_hooks", "network.upstream_ca_file"}) {
		t.Fatalf("keys %v", keys)
	}
	c := b
	c.DecisionHooks = []config.DecisionHook{{URL: "https://opa.example.com/v1/data/sandpit", Timeout: config.Duration(time.Second)}}
	if keys := changedRestartKeys(b, c); !slices.Equal(keys, []string{"decision_hooks"}) {
		t.Fatalf("keys %v", keys)
	}
}
