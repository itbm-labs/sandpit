package guestproto

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// FuzzKitConfigValidate reads a KitConfig from JSON, as the guest agent
// reads Config.Kit, and validates it. Validate must not panic. A config
// that Validate takes must keep its paths out of the Sandpit system paths,
// stay in the limits, and still be valid after a JSON round trip.
func FuzzKitConfigValidate(f *testing.F) {
	good, err := json.Marshal(validKitConfig())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	f.Add([]byte(`{}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{"files":[{"path":"/run/sandpit-kit/x","content":""}]}`))
	f.Add([]byte(`{"install":[{"kit":"k","argv":["sh"],"background":true}]}`))
	f.Add([]byte(`{"startup":[{"kit":"k","argv":["sh"],"user":"daemon"}]}`))
	f.Add([]byte(`{"confine":{"seccomp":"off","pidns":"child","caps":["CAP_SYS_ADMIN"],"devices":["/dev/fuse"]}}`))
	f.Add([]byte(`{"runtime_env":{"A":"1","1B":"2"}}`))
	f.Add([]byte(`{"context":[{"path":".codex/config.toml","merge":{"a":1},"format":"toml-table"}]}`))
	f.Add([]byte(`{"skills":[{"name":"..","source":"/a","target":"/.sandpit"}]}`))
	f.Add([]byte(`{"launch":["","x"]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > MaxFrame {
			return
		}
		var k *KitConfig
		if err := json.Unmarshal(b, &k); err != nil {
			return
		}
		if err := k.Validate(); err != nil {
			return
		}
		if n := len(k.Install) + len(k.Startup); n > MaxKitHooks {
			t.Fatalf("Validate took %d hooks", n)
		}
		for _, h := range k.Install {
			if h.Background {
				t.Fatal("Validate took a background install hook")
			}
		}
		for _, h := range slices.Concat(k.Install, k.Startup) {
			if len(h.Argv) == 0 || h.Argv[0] == "" {
				t.Fatal("Validate took a hook with no command")
			}
			if h.User != KitUserImage && h.User != KitUserAgent && h.User != KitUserRoot {
				t.Fatalf("Validate took the hook user %q", h.User)
			}
		}
		if len(k.Launch) > 0 && k.Launch[0] == "" {
			t.Fatal("Validate took a launch command with an empty first argument")
		}
		if len(k.Files) > MaxKitFiles {
			t.Fatalf("Validate took %d files", len(k.Files))
		}
		for _, kf := range k.Files {
			if !strings.HasPrefix(kf.Path, "/") || len(kf.Content) > MaxKitFileBytes {
				t.Fatalf("Validate took the file %q with %d bytes", kf.Path, len(kf.Content))
			}
			if pathWithin(kf.Path, KitDir) || pathWithin(kf.Path, GuestDir) || pathWithin(KitDir, kf.Path) {
				t.Fatalf("Validate took a file in or over a system path: %q", kf.Path)
			}
		}
		for _, s := range k.Skills {
			if pathWithin(s.Target, KitDir) || pathWithin(s.Target, GuestDir) || pathWithin(KitDir, s.Target) {
				t.Fatalf("Validate took a skill target in or over a system path: %q", s.Target)
			}
			if pathWithin(s.Source, KitDir) {
				t.Fatalf("Validate took a skill source in the kit folder: %q", s.Source)
			}
		}
		switch k.Confine.Seccomp {
		case "", KitSeccompDefault, KitSeccompOff:
		default:
			t.Fatalf("Validate took the seccomp value %q", k.Confine.Seccomp)
		}
		switch k.Confine.PIDNS {
		case "", KitPIDNSInitial, KitPIDNSChild:
		default:
			t.Fatalf("Validate took the pidns value %q", k.Confine.PIDNS)
		}
		out, err := json.Marshal(k)
		if err != nil {
			t.Fatalf("marshal a valid config: %v", err)
		}
		if len(out) > MaxKitConfigBytes {
			t.Fatalf("a valid config has %d bytes as JSON", len(out))
		}
		var back *KitConfig
		if err := json.Unmarshal(out, &back); err != nil {
			t.Fatalf("read back a valid config: %v", err)
		}
		if err := back.Validate(); err != nil {
			t.Fatalf("a valid config is not valid after a round trip: %v", err)
		}
	})
}

// FuzzSSHServe reads a Request with an SSHServe from a frame, as the guest
// agent reads an OpSSHServe call, and validates it. Neither may panic. A
// request that Validate takes stays in the limits, and its String form
// never shows the host key.
func FuzzSSHServe(f *testing.F) {
	frame := func(v any) []byte {
		var buf bytes.Buffer
		if err := WriteJSON(&buf, v); err != nil {
			f.Fatal(err)
		}
		return buf.Bytes()
	}
	f.Add(frame(Request{Op: OpSSHServe, SSH: &SSHServe{HostKey: []byte(testHostKey), Users: []string{"agent", "root"}}}))
	f.Add(frame(Request{Op: OpSSHServe, SSH: &SSHServe{HostKey: []byte("x"), Users: []string{"Agent"}}}))
	f.Add(frame(Request{Op: OpSSHServe}))
	f.Add(frame(Request{Op: OpSSHServe, SSH: &SSHServe{HostKey: []byte(testHostKey), Users: []string{"a", "b", "c", "d", "e"}}}))
	f.Add([]byte{0, 0, 0, 2, '{', '}'})
	f.Fuzz(func(t *testing.T, b []byte) {
		var req Request
		if err := ReadJSON(bytes.NewReader(b), &req); err != nil {
			return
		}
		s := req.SSH
		if err := s.Validate(); err != nil {
			return
		}
		if len(s.HostKey) == 0 || len(s.HostKey) > MaxSSHHostKey {
			t.Fatalf("Validate took a host key of %d bytes", len(s.HostKey))
		}
		if len(s.Users) == 0 || len(s.Users) > MaxSSHUsers {
			t.Fatalf("Validate took %d users", len(s.Users))
		}
		for _, u := range s.Users {
			if !validSSHUser(u) {
				t.Fatalf("Validate took the user %q", u)
			}
		}
		if len(s.HostKey) >= 16 && strings.Contains(s.String(), string(s.HostKey)) {
			t.Fatal("String shows the host key")
		}
	})
}
