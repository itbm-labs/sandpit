package guestproto

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

type echo struct{}

func (echo) Serve(req Request, st net.Conn) {
	defer st.Close()
	switch req.Op {
	case OpHello:
		WriteJSON(st, Response{OK: true, Version: Version})
	case OpFilesGet:
		WriteJSON(st, Response{OK: true})
		st.Write([]byte("tar-data"))
	default:
		WriteJSON(st, Response{OK: false, Error: "unknown op"})
	}
}

func TestClient(t *testing.T) {
	a, b := net.Pipe()
	go Serve(b, echo{})
	c, hello, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if hello.Version != Version {
		t.Fatalf("bad hello %+v", hello)
	}
	st, _, err := c.Stream(Request{Op: OpFilesGet, Path: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(st)
	if string(data) != "tar-data" {
		t.Fatalf("got %q", data)
	}
	if _, err := c.Call(Request{Op: "nope"}); err == nil || err.Error() != "unknown op" {
		t.Fatalf("want guest error, got %v", err)
	}
}

// A stream that the guest opens is a protocol error: the daemon ends the
// session, so that the guest cannot make it hold the data of the stream.
func TestClientRefusesGuestStreams(t *testing.T) {
	a, b := net.Pipe()
	guest := make(chan *yamux.Session, 1)
	go func() {
		ys, err := yamux.Server(b, yamuxConfig())
		if err != nil {
			close(guest)
			return
		}
		st, err := ys.AcceptStream()
		if err != nil {
			close(guest)
			return
		}
		var req Request
		_ = ReadJSON(st, &req)
		_ = WriteJSON(st, Response{OK: true, Version: Version})
		_ = st.Close()
		guest <- ys
	}()
	c, _, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ys := <-guest
	if ys == nil {
		t.Fatal("the fake guest failed")
	}
	defer ys.Close()
	go func() {
		for range 8 {
			st, err := ys.OpenStream()
			if err != nil {
				return
			}
			go func() { _, _ = st.Write(make([]byte, 128<<10)) }()
		}
	}()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the session goes on after the guest opened streams")
	}
	if _, err := c.Call(Request{Op: OpHealth}); err == nil {
		t.Fatal("a call worked on the closed session")
	}
}

func TestTyped(t *testing.T) {
	var buf bytes.Buffer
	WriteTyped(&buf, FrameStdout, []byte("hi"))
	typ, data, err := ReadTyped(&buf)
	if err != nil || typ != FrameStdout || string(data) != "hi" {
		t.Fatalf("got %d %q %v", typ, data, err)
	}
}

// roundTrip writes v as a JSON frame, checks the JSON text, and reads the
// frame back into a new value of the same type.
func roundTrip[T any](t *testing.T, v T, want string) {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteJSON(&buf, v); err != nil {
		t.Fatal(err)
	}
	if got := string(buf.Bytes()[4:]); got != want {
		t.Errorf("%T as JSON:\n got %s\nwant %s", v, got, want)
	}
	var back T
	if err := ReadJSON(&buf, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, v) {
		t.Errorf("%T after a round trip: got %+v, want %+v", v, back, v)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	roundTrip(t, Layer{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Size: 1234},
		`{"media_type":"application/vnd.oci.image.layer.v1.tar+gzip","size":1234}`)
	roundTrip(t, SSHAgentConn{PID: 42, Command: "ssh", User: "agent"},
		`{"pid":42,"command":"ssh","user":"agent"}`)
	roundTrip(t, FSEvent{Root: 1, Path: "src/main.go", Kind: FSWrite, Dir: false},
		`{"root":1,"path":"src/main.go","kind":"write","dir":false}`)
	roundTrip(t, FSBatch{Events: []FSEvent{
		{Root: 0, Path: "a", Kind: FSCreate, Dir: true},
		{Root: 0, Kind: FSOverflow},
	}}, `{"events":[{"root":0,"path":"a","kind":"create","dir":true},{"root":0,"path":"","kind":"overflow","dir":false}]}`)
	roundTrip(t, FSAck{N: 2, Skipped: 1}, `{"n":2,"skipped":1}`)
	roundTrip(t, Share{Tag: "ws0", Path: "/home/agent/workspace", ReadOnly: true},
		`{"tag":"ws0","path":"/home/agent/workspace","read_only":true}`)
	roundTrip(t, Shadow{Index: 3, GuestPath: "/home/agent/workspace/node_modules"},
		`{"index":3,"guest_path":"/home/agent/workspace/node_modules"}`)
	roundTrip(t, NetConfig{MAC: "02:00:00:00:00:01", Address: "192.168.127.2/30", Gateway: "192.168.127.1", MTU: 1500},
		`{"mac":"02:00:00:00:00:01","address":"192.168.127.2/30","gateway":"192.168.127.1","mtu":1500}`)
	roundTrip(t, BootConfig{
		Mode:       BootModeSandbox,
		BaseSerial: DiskSerialBase,
		RWSerial:   DiskSerialRW,
		Shares:     []Share{{Tag: "ws0", Path: "/w"}},
		Shadows:    []Shadow{{Index: 0, GuestPath: "/w/node_modules"}},
		Net:        NetConfig{MAC: "02:00:00:00:00:01", Address: "192.168.127.2/30", Gateway: "192.168.127.1", MTU: 1500},
		DockerDir:  "/var/lib/docker",
	}, `{"mode":"sandbox","base_serial":"sandpit-base","rw_serial":"sandpit-rw",`+
		`"shares":[{"tag":"ws0","path":"/w","read_only":false}],`+
		`"shadows":[{"index":0,"guest_path":"/w/node_modules"}],`+
		`"net":{"mac":"02:00:00:00:00:01","address":"192.168.127.2/30","gateway":"192.168.127.1","mtu":1500},`+
		`"docker_dir":"/var/lib/docker"}`)
	roundTrip(t, BootConfig{Mode: BootModeBuild},
		`{"mode":"build","base_serial":"","rw_serial":"","shares":null,"shadows":null,`+
			`"net":{"mac":"","address":"","gateway":"","mtu":0},"docker_dir":""}`)

	roundTrip(t, Request{Op: OpPortForward, GuestPort: 3000}, `{"op":"port.forward","guest_port":3000}`)
	roundTrip(t, Request{Op: OpFSEvents, Roots: []string{"/w", "/x"}}, `{"op":"fs.events","roots":["/w","/x"]}`)
	roundTrip(t, Request{Op: OpDiskBuild, Layers: []Layer{{MediaType: "m", Size: 1}}},
		`{"op":"disk.build","layers":[{"media_type":"m","size":1}]}`)
	roundTrip(t, Request{Op: OpSSHAgentAccept}, `{"op":"ssh-agent.accept"}`)
	roundTrip(t, Response{OK: true, Version: Version, Features: []string{FeatureFSEvents}, Limited: []string{LimitedDockerNetwork}},
		`{"ok":true,"version":1,"features":["fs-events"],"limited":["docker-network"]}`)
	// An answer with no features and no limits has no such keys, as the
	// answer of an older guest agent.
	roundTrip(t, Response{OK: true, Version: Version}, `{"ok":true,"version":1}`)
}

// The new Config fields have snake_case keys, and an older config with no
// such keys still parses.
func TestConfigFields(t *testing.T) {
	cfg := Config{SSHAgent: true, DockerSNAT: true, DockerLegacyIPTables: true}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ssh_agent", "docker_snat", "docker_legacy_iptables"} {
		if m[k] != true {
			t.Errorf("key %q is %v, want true", k, m[k])
		}
	}
	var back Config
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !back.SSHAgent || !back.DockerSNAT || !back.DockerLegacyIPTables {
		t.Errorf("got %+v after a round trip", back)
	}
	var old Config
	if err := json.Unmarshal([]byte(`{"sandbox_id":"s1","docker":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.SSHAgent || old.DockerSNAT || old.DockerLegacyIPTables || !old.Docker {
		t.Errorf("an older config gives %+v", old)
	}
}

// The values of the protocol are fixed: a change breaks the running
// sandboxes of an older daemon or guest agent.
func TestWireValues(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{OpPortForward, "port.forward"},
		{OpSSHAgentAccept, "ssh-agent.accept"},
		{OpFSEvents, "fs.events"},
		{OpDiskBuild, "disk.build"},
		{FeaturePortForward, "port-forward"},
		{FeatureSSHAgent, "ssh-agent"},
		{FeatureFSEvents, "fs-events"},
		{FeatureDiskBuild, "disk-build"},
		{LimitedDockerNetwork, "docker-network"},
		{SSHAgentSocket, "/run/sandpit-ssh/agent.sock"},
		{BootConfigPath, "/vm.json"},
		{BootModeSandbox, "sandbox"},
		{BootModeBuild, "build"},
		{DiskSerialBase, "sandpit-base"},
		{DiskSerialRW, "sandpit-rw"},
		{FSCreate, "create"},
		{FSWrite, "write"},
		{FSRemove, "remove"},
		{FSRename, "rename"},
		{FSAttrib, "attrib"},
		{FSOverflow, "overflow"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
	if Version != 1 || FrameFwdData != 16 || FrameFwdCloseWrite != 17 || MaxFwdData != 64<<10 ||
		VsockPort != 1024 || MaxFSBatch != 1024 || MaxFSPath != 4096 {
		t.Error("a numeric protocol value changed")
	}
	if MaxFwdData+1 > MaxFrame {
		t.Error("a FrameFwdData frame with MaxFwdData bytes is larger than MaxFrame")
	}
}

// The hello answer gives the features and limits to the daemon.
func TestHelloFeatures(t *testing.T) {
	a, b := net.Pipe()
	go Serve(b, featureGuest{})
	c, hello, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !reflect.DeepEqual(hello.Features, []string{FeaturePortForward}) ||
		!reflect.DeepEqual(hello.Limited, []string{LimitedDockerNetwork}) {
		t.Fatalf("bad hello %+v", hello)
	}

	// An older guest agent gives no features and no limits.
	a, b = net.Pipe()
	go Serve(b, echo{})
	old, hello, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if hello.Features != nil || hello.Limited != nil {
		t.Fatalf("an older guest agent gives the hello %+v", hello)
	}
}

type featureGuest struct{}

func (featureGuest) Serve(req Request, st net.Conn) {
	defer st.Close()
	WriteJSON(st, Response{OK: true, Version: Version, Features: []string{FeaturePortForward}, Limited: []string{LimitedDockerNetwork}})
}

func FuzzReadTyped(f *testing.F) {
	f.Add([]byte{0, 0, 0, 3, 1, 'h', 'i'})
	f.Add([]byte{0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _, _ = ReadTyped(bytes.NewReader(b))
		var r Request
		_ = ReadJSON(bytes.NewReader(b), &r)
		var resp Response
		_ = ReadJSON(bytes.NewReader(b), &resp)
		var conn SSHAgentConn
		_ = ReadJSON(bytes.NewReader(b), &conn)
		var ack FSAck
		_ = ReadJSON(bytes.NewReader(b), &ack)
	})
}
