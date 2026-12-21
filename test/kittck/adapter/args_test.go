package main

import (
	"errors"
	"path"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseArgs(t *testing.T) {
	for _, tc := range []struct {
		name string
		argv []string
		want *invocation
	}{
		{"capabilities", []string{"capabilities"}, &invocation{Verb: "capabilities"}},
		{
			"create with all flags",
			[]string{
				"create", "/fx/sbx", "/fx/extra",
				"--arg", "a=1", "--arg=b=2=3", "--env", "E=x",
				"--name", "kit-tck-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
				"--workspace-mode", "internal",
				"--skills-host-mode", "readonly", "--skills-host-store", "empty",
				"--ssh-agent", "/run/agent.sock", "--ssh-known-hosts", "/tmp/kh",
				"--git-identity-config", "off", "--docker-auth-config", "/tmp/auth.json",
				"--open-url-isolated", "--open-url-budget", "3",
				"--clipboard-isolated", "/tmp/clip/",
				"--reject-capability", "volume@1", "--reject-capability", "com.docker.sandbox/lifecycle@1",
			},
			&invocation{
				Verb: "create",
				Kits: []string{"/fx/sbx", "/fx/extra"},
				Create: createOpts{
					Name:              "kit-tck-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
					WorkspaceMode:     "internal",
					OpenURLIsolated:   true,
					OpenURLBudget:     3,
					BudgetSet:         true,
					ClipboardIsolated: "/tmp/clip",
					DockerAuthConfig:  "/tmp/auth.json",
					GitIdentityConfig: "off",
					SkillsHostMode:    "readonly",
					SkillsHostStore:   "empty",
					SSHAgent:          "/run/agent.sock",
					SSHKnownHosts:     "/tmp/kh",
					Rejects:           []string{"volume@1", "com.docker.sandbox/lifecycle@1"},
					Args:              []kv{{"a", "1"}, {"b", "2=3"}},
					Env:               []kv{{"E", "x"}},
				},
			},
		},
		{"create with a reference", []string{"create", "docker.io/library/kit:1"}, &invocation{Verb: "create", Kits: []string{"docker.io/library/kit:1"}}},
		{
			"exec",
			[]string{"exec", "sb-1", "--cwd", "/work", "--env", "A=", "--", "sh", "-c", "--", "--cwd"},
			&invocation{Verb: "exec", ID: "sb-1", Cwd: "/work", Env: []kv{{"A", ""}}, Argv: []string{"sh", "-c", "--", "--cwd"}},
		},
		{"recreate", []string{"recreate", "sb-1"}, &invocation{Verb: "recreate", ID: "sb-1", Kits: []string{}}},
		{
			"recreate with kits and args",
			[]string{"recreate", "sb-1", "/fx/a", "--arg", "x=y"},
			&invocation{Verb: "recreate", ID: "sb-1", Kits: []string{"/fx/a"}, Args: []kv{{"x", "y"}}},
		},
		{"rm", []string{"rm", "sb.1"}, &invocation{Verb: "rm", ID: "sb.1"}},
		{"volume-rm", []string{"volume-rm", "sb-1"}, &invocation{Verb: "volume-rm", ID: "sb-1"}},
		{"volume-rm with a path", []string{"volume-rm", "sb-1", "/data"}, &invocation{Verb: "volume-rm", ID: "sb-1", Path: "/data"}},
		{"host-mounts", []string{"host-mounts", "/fx/host-mount"}, &invocation{Verb: "host-mounts", ID: "/fx/host-mount"}},
		{"host-mount-read", []string{"host-mount-read", "0123-abcd", "a/b.txt"}, &invocation{Verb: "host-mount-read", ID: "0123-abcd", Path: "a/b.txt"}},
		{"selection-policy clears", []string{"selection-policy", "sb-1"}, &invocation{Verb: "selection-policy", ID: "sb-1"}},
		{
			"selection-policy",
			[]string{"selection-policy", "sb-1", "--reject-capability", "volume@1"},
			&invocation{Verb: "selection-policy", ID: "sb-1", Rejects: []string{"volume@1"}},
		},
		{"check-report", []string{"check-report", "--waivers", "w.txt", "r.json"}, &invocation{Verb: "check-report", Report: "r.json", Waivers: "w.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseArgs(tc.argv)
			if err != nil {
				t.Fatalf("parseArgs: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseArgs\n got %#v\nwant %#v", got, tc.want)
			}
		})
	}
}

func TestParseArgsRefuses(t *testing.T) {
	long := strings.Repeat("a", maxTokenBytes+1)
	for _, argv := range [][]string{
		nil,
		{"run"},
		{"capabilities", "x"},
		{"create"},
		{"create", "--name", "sb"},
		{"create", "/k", "--name", "a"},
		{"create", "/k", "--name", "0123456789ab0"[:12]},
		{"create", "/k", "--name", "-bad"},
		{"create", "/k", "--name", "a..b"},
		{"create", "/k", "--name", "x", "--name", "y"},
		{"create", "/k", "--workspace-mode", "shared"},
		{"create", "/k", "--open-url-budget", "-1"},
		{"create", "/k", "--open-url-budget", "x"},
		{"create", "/k", "--open-url-isolated=true"},
		{"create", "/k", "--skills-host-mode", "readwrite"},
		{"create", "/k", "--skills-host-store", "full"},
		{"create", "/k", "--ssh-agent", "relative.sock"},
		{"create", "/k", "--git-identity-config", "gitconfig"},
		{"create", "/k", "--clipboard-isolated", "/a\nb"},
		{"create", "/k", "--reject-capability", "volume"},
		{"create", "/k", "--reject-capability", "Volume@1"},
		{"create", "/k", "--reject-capability", "volume@01"},
		{"create", "/k", "--arg", "novalue"},
		{"create", "/k", "--arg", "=v"},
		{"create", "/k", "--arg", "a=1", "--arg", "a=2"},
		{"create", "/k", "--unknown"},
		{"create", "/k", "--arg"},
		{"create", "/k\x1b[2J"},
		{"create", "/k\x00"},
		{"create", long},
		{"exec", "sb-1"},
		{"exec", "sb-1", "--"},
		{"exec", "--", "true"},
		{"exec", "sb-1", "sb-2", "--", "true"},
		{"exec", "sb-1", "--cwd", "work", "--", "true"},
		{"exec", "sb-1", "--env", "A", "--", "true"},
		{"recreate"},
		{"recreate", "s"},
		{"stop"},
		{"stop", "a", "b"},
		{"status", "a_b"},
		{"volume-rm", "sb-1", "data"},
		{"volume-rm", "sb-1", "/data/"},
		{"volume-rm", "sb-1", "/a", "/b"},
		{"host-mount-read", "id", "/abs"},
		{"host-mount-read", "id", "../up"},
		{"host-mount-read", "id", "a/../../b"},
		{"host-mount-read", "id", "."},
		{"host-mount-read", "id/x", "a"},
		{"host-mount-rm", ""},
		{"selection-policy", "sb-1", "--reject-capability", "x"},
		{"check-report"},
		{"check-report", "--waivers", "", "r.json"},
	} {
		inv, err := parseArgs(argv)
		if err == nil {
			t.Errorf("parseArgs(%q) = %#v, want an error", argv, inv)
			continue
		}
		var u *usageError
		if !errors.As(err, &u) {
			t.Errorf("parseArgs(%q): %T is not a usage error", argv, err)
		}
	}
	many := make([]string, maxTokens+1)
	for i := range many {
		many[i] = "x"
	}
	many[0] = "capabilities"
	if _, err := parseArgs(many); err == nil {
		t.Error("parseArgs takes too many arguments")
	}
}

// TestParseArgsKeepsGuestText checks that an error of the parser never
// repeats a control character of the input.
func TestParseArgsKeepsGuestText(t *testing.T) {
	_, err := parseArgs([]string{"create", "/k", "--\x1b]52;c;aGk=\x07"})
	if err == nil || strings.ContainsAny(err.Error(), "\x1b\x07") {
		t.Fatalf("error %q", err)
	}
}

// FuzzAdapterArgs checks that the parser of the adapter command line
// never panics, and that each command line it takes has values that the
// verbs can use without more checks.
func FuzzAdapterArgs(f *testing.F) {
	for _, s := range []string{
		"capabilities",
		"create\x00/fx/sbx\x00--arg\x00a=1\x00--name\x00kit-tck-AB\x00--workspace-mode\x00host",
		"create\x00/fx/a\x00--clipboard-isolated=/tmp/c\x00--open-url-budget\x002\x00--open-url-isolated",
		"exec\x00sb-1\x00--cwd\x00/w\x00--env\x00A=B\x00--\x00sh\x00-c\x00exit 3",
		"recreate\x00sb-1\x00/fx/b\x00--arg\x00x=y",
		"volume-rm\x00sb-1\x00/data",
		"host-mount-read\x00abc-def\x00dir/file",
		"selection-policy\x00sb-1\x00--reject-capability\x00volume@1",
		"check-report\x00--waivers\x00w\x00r",
		"status\x00a.b-c",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		argv := strings.Split(s, "\x00")
		inv, err := parseArgs(argv)
		if err != nil {
			var u *usageError
			if !errors.As(err, &u) {
				t.Fatalf("error %T is not a usage error", err)
			}
			if strings.ContainsAny(err.Error(), "\x1b\x07\r") {
				t.Fatalf("error %q has a control character", err)
			}
			return
		}
		if inv.Verb != argv[0] {
			t.Fatalf("verb %q, want %q", inv.Verb, argv[0])
		}
		switch inv.Verb {
		case verbCreate:
			if len(inv.Kits) == 0 {
				t.Fatal("create with no kit")
			}
			for _, k := range inv.Kits {
				if checkKitOperand(k) != nil {
					t.Fatalf("kit operand %q", k)
				}
			}
			o := inv.Create
			if o.Name != "" && checkSandboxID(o.Name) != nil {
				t.Fatalf("name %q", o.Name)
			}
			for _, p := range []string{o.ClipboardIsolated, o.DockerAuthConfig, o.SSHAgent, o.SSHKnownHosts} {
				if p != "" && (!path.IsAbs(p) || path.Clean(p) != p) {
					t.Fatalf("path %q", p)
				}
			}
			if o.OpenURLBudget < 0 || o.OpenURLBudget > maxBudget {
				t.Fatalf("budget %d", o.OpenURLBudget)
			}
			for _, r := range o.Rejects {
				if !validType(r) {
					t.Fatalf("type %q", r)
				}
			}
			checkPairs(t, o.Args)
			checkPairs(t, o.Env)
		case verbExec:
			if len(inv.Argv) == 0 || checkSandboxID(inv.ID) != nil {
				t.Fatalf("exec %#v", inv)
			}
			if inv.Cwd != "" && !strings.HasPrefix(inv.Cwd, "/") {
				t.Fatalf("cwd %q", inv.Cwd)
			}
			checkPairs(t, inv.Env)
		case verbHostMountRead:
			if checkMountID(inv.ID) != nil || strings.HasPrefix(inv.Path, "/") ||
				inv.Path == ".." || strings.HasPrefix(inv.Path, "../") || path.Clean(inv.Path) != inv.Path {
				t.Fatalf("host-mount-read %#v", inv)
			}
		case verbHostMountRm:
			if checkMountID(inv.ID) != nil {
				t.Fatalf("host-mount-rm %q", inv.ID)
			}
		case verbCapabilities, verbCheckReport, verbHostMounts:
		default:
			if checkSandboxID(inv.ID) != nil {
				t.Fatalf("sandbox ID %q", inv.ID)
			}
			if strings.ContainsAny(inv.ID, "/\\") || !utf8.ValidString(inv.ID) {
				t.Fatalf("sandbox ID %q is not one path element", inv.ID)
			}
		}
	})
}

func checkPairs(t *testing.T, list []kv) {
	t.Helper()
	seen := map[string]bool{}
	for _, p := range list {
		if p.Name == "" || strings.Contains(p.Name, "=") || seen[p.Name] {
			t.Fatalf("pair %#v", p)
		}
		seen[p.Name] = true
	}
}
