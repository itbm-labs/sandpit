package guestproto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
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

// silent answers hello, and reads each other request to its end.
type silent struct {
	started chan struct{}
	ended   chan error
}

func (h silent) Serve(req Request, st net.Conn) {
	defer st.Close()
	if req.Op == OpHello {
		WriteJSON(st, Response{OK: true, Version: Version})
		return
	}
	h.started <- struct{}{}
	_, err := st.Read(make([]byte, 1))
	h.ended <- err
}

// A call whose context ends closes its stream, so that the guest sees that
// the client has gone.
func TestClientContext(t *testing.T) {
	a, b := net.Pipe()
	h := silent{started: make(chan struct{}, 1), ended: make(chan error, 1)}
	go Serve(b, h)
	c, _, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, call := range []func(context.Context) error{
		func(ctx context.Context) error { _, err := c.CallContext(ctx, Request{Op: OpExecStart}); return err },
		func(ctx context.Context) error {
			_, _, err := c.StreamContext(ctx, Request{Op: OpExecAttach})
			return err
		},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		got := make(chan error, 1)
		go func() { got <- call(ctx) }()
		<-h.started
		cancel()
		select {
		case err := <-got:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("the call returned %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the call did not return after the end of its context")
		}
		select {
		case err := <-h.ended:
			if err != io.EOF {
				t.Errorf("the guest read %v, want EOF", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the guest does not see the end of the call")
		}
		if err := call(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("a call with an ended context returned %v", err)
		}
	}
}

// The end of the context after the return does not change the stream.
func TestStreamAfterContext(t *testing.T) {
	a, b := net.Pipe()
	go Serve(b, echo{})
	c, _, err := NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	st, _, err := c.StreamContext(ctx, Request{Op: OpFilesGet, Path: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	time.Sleep(20 * time.Millisecond)
	if data, err := io.ReadAll(st); err != nil || string(data) != "tar-data" {
		t.Fatalf("read %q, %v", data, err)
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
	roundTrip(t, BootConfig{Mode: BootModeSandbox, BaseSerial: "a", LayersSerial: "b", RWSerial: "c"},
		`{"mode":"sandbox","base_serial":"a","layers_serial":"b","rw_serial":"c","shares":null,"shadows":null,`+
			`"net":{"mac":"","address":"","gateway":"","mtu":0},"docker_dir":""}`)
	roundTrip(t, BootConfig{Mode: BootModeBuild},
		`{"mode":"build","base_serial":"","rw_serial":"","shares":null,"shadows":null,`+
			`"net":{"mac":"","address":"","gateway":"","mtu":0},"docker_dir":""}`)

	roundTrip(t, Request{Op: OpPortForward, GuestPort: 3000}, `{"op":"port.forward","guest_port":3000}`)
	roundTrip(t, Request{Op: OpFSEvents, Roots: []string{"/w", "/x"}}, `{"op":"fs.events","roots":["/w","/x"]}`)
	roundTrip(t, Request{Op: OpDiskBuild, Layers: []Layer{{MediaType: "m", Size: 1}}},
		`{"op":"disk.build","layers":[{"media_type":"m","size":1}]}`)
	roundTrip(t, Request{Op: OpSSHAgentAccept}, `{"op":"ssh-agent.accept"}`)
	roundTrip(t, Response{OK: true, Version: Version, Features: []string{FeatureFSEvents}, Limited: []string{LimitedDockerNetwork}, Boot: "prepare the agent user"},
		`{"ok":true,"version":1,"features":["fs-events"],"limited":["docker-network"],"boot":"prepare the agent user"}`)
	// An answer with no features and no limits has no such keys, as the
	// answer of an older guest agent.
	roundTrip(t, Response{OK: true, Version: Version}, `{"ok":true,"version":1}`)
}

// The types of review mode, the BROWSER shim, the agent files, the layer
// export and the vsock network keep their JSON keys after a round trip.
func TestJSONRoundTripNewTypes(t *testing.T) {
	roundTrip(t, ReviewEntry{
		Path: "src/main.go", Type: ReviewFile, Mode: 0o644, Size: 12, SHA256: "ab", Since: 1700000000000000000,
	}, `{"path":"src/main.go","type":"file","mode":420,"size":12,"sha256":"ab","since":1700000000000000000}`)
	roundTrip(t, ReviewEntry{Path: "a", Type: ReviewDirectory, Mode: 0o755, Opaque: true, Redirect: true},
		`{"path":"a","type":"dir","mode":493,"opaque":true,"redirect":true}`)
	roundTrip(t, ReviewEntry{Path: "l", Type: ReviewSymlink, Link: "../x", RawName: true},
		`{"path":"l","type":"symlink","link":"../x","raw_name":true}`)
	roundTrip(t, ReviewBatch{Entries: []ReviewEntry{{Path: "w", Type: ReviewWhiteout}}, Done: true, Truncated: true},
		`{"entries":[{"path":"w","type":"whiteout"}],"done":true,"truncated":true}`)
	roundTrip(t, ReviewBatch{Entries: []ReviewEntry{{Path: "o", Type: ReviewOther}}},
		`{"entries":[{"path":"o","type":"other"}]}`)
	roundTrip(t, ReviewConfig{Path: "/home/me/app", Upper: ReviewUpperDir, UserXattr: true},
		`{"path":"/home/me/app","upper":"/run/sandpit-review/upper","user_xattr":true}`)
	roundTrip(t, ReviewPrune{Path: "a/b", Type: ReviewFile, SHA256: "cd"}, `{"path":"a/b","type":"file","sha256":"cd"}`)
	roundTrip(t, ReviewPrune{Path: "l", Type: ReviewSymlink, Link: "t"}, `{"path":"l","type":"symlink","link":"t"}`)
	roundTrip(t, BootReview{Share: "m0", Path: "/home/me/app"}, `{"share":"m0","path":"/home/me/app"}`)

	roundTrip(t, BrowserOpen{URL: "https://example.com/login", PID: 7, Command: "claude", User: "agent"},
		`{"url":"https://example.com/login","pid":7,"command":"claude","user":"agent"}`)
	roundTrip(t, BrowserResult{Opened: true}, `{"opened":true}`)
	roundTrip(t, BrowserResult{Message: "Open this URL in a browser on the host"},
		`{"opened":false,"message":"Open this URL in a browser on the host"}`)
	roundTrip(t, AgentFile{
		Path:      ".claude/.credentials.json",
		Merge:     map[string]json.RawMessage{"claudeAiOauth": json.RawMessage(`{"a":1}`)},
		KeepIfSet: true,
		Marker:    "sandpit",
		Mode:      0o600,
	}, `{"path":".claude/.credentials.json","merge":{"claudeAiOauth":{"a":1}},"keep_if_set":true,"marker":"sandpit","mode":384}`)

	roundTrip(t, LayerEnd{OK: true, Entries: 3, Bytes: 4096}, `{"ok":true,"entries":3,"bytes":4096}`)
	roundTrip(t, LayerEnd{Error: "disk full"}, `{"ok":false,"error":"disk full","entries":0,"bytes":0}`)

	roundTrip(t, NetConfig{MAC: "02:00:00:00:00:01", Address: "192.168.127.2/30", Gateway: "192.168.127.1", Transport: NetTransportVsock},
		`{"mac":"02:00:00:00:00:01","address":"192.168.127.2/30","gateway":"192.168.127.1","mtu":0,"transport":"vsock"}`)

	roundTrip(t, Request{Op: OpReviewGet, Paths: []string{"a", "b/c"}}, `{"op":"review.get","paths":["a","b/c"]}`)
	roundTrip(t, Request{Op: OpReviewList}, `{"op":"review.list"}`)
	roundTrip(t, Request{Op: OpBrowserAccept}, `{"op":"browser.accept"}`)
	roundTrip(t, Request{Op: OpAgentFiles, Files: []AgentFile{{Path: ".codex/auth.json", Merge: map[string]json.RawMessage{"k": json.RawMessage(`"v"`)}}}},
		`{"op":"agent.files","files":[{"path":".codex/auth.json","merge":{"k":"v"}}]}`)
	roundTrip(t, Request{Op: OpLayerExport, Exclude: []string{"/home/me/app"}}, `{"op":"layer.export","exclude":["/home/me/app"]}`)

	roundTrip(t, Config{
		SandboxID:      "s1",
		Review:         &ReviewConfig{Path: "/w", Upper: ReviewUpperDir},
		Browser:        true,
		Files:          []AgentFile{{Path: "f", Merge: map[string]json.RawMessage{"k": json.RawMessage(`1`)}}},
		RegistryMirror: "http://registry.sandpit.internal:5000",
	}, `{"sandbox_id":"s1","name":"","hostname":"","agent_user":"","agent_uid":0,"agent_gid":0,"agent_home":"",`+
		`"workdir":"","agent_command":null,"agent_autostart":false,"env":null,"docker":false,"sudo":false,`+
		`"ssh_agent":false,"docker_snat":false,"docker_legacy_iptables":false,`+
		`"review":{"path":"/w","upper":"/run/sandpit-review/upper"},"browser":true,`+
		`"files":[{"path":"f","merge":{"k":1}}],"registry_mirror":"http://registry.sandpit.internal:5000"}`)

	// A config with no new fields has no new keys, so that its JSON does
	// not change.
	b, err := json.Marshal(Config{SandboxID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"review", "browser", "files", "registry_mirror"} {
		if bytes.Contains(b, []byte(`"`+k+`"`)) {
			t.Errorf("the JSON of an empty config has the key %q: %s", k, b)
		}
	}
}

// The new Config fields have snake_case keys, and an older config with no
// such keys still parses.
func TestConfigFields(t *testing.T) {
	cfg := Config{SSHAgent: true, DockerSNAT: true, DockerLegacyIPTables: true, DockerAnnounce: true, DockerContainerCA: true}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ssh_agent", "docker_snat", "docker_legacy_iptables", "docker_announce", "docker_container_ca"} {
		if m[k] != true {
			t.Errorf("key %q is %v, want true", k, m[k])
		}
	}
	var back Config
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !back.SSHAgent || !back.DockerSNAT || !back.DockerLegacyIPTables || !back.DockerAnnounce || !back.DockerContainerCA {
		t.Errorf("got %+v after a round trip", back)
	}
	var old Config
	if err := json.Unmarshal([]byte(`{"sandbox_id":"s1","docker":true}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.SSHAgent || old.DockerSNAT || old.DockerLegacyIPTables || old.DockerAnnounce || old.DockerContainerCA || !old.Docker {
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
		{DiskSerialLayers, "sandpit-layers"},
		{DiskSerialRW, "sandpit-rw"},
		{FSCreate, "create"},
		{FSWrite, "write"},
		{FSRemove, "remove"},
		{FSRename, "rename"},
		{FSAttrib, "attrib"},
		{FSOverflow, "overflow"},
		{OpReviewList, "review.list"},
		{OpReviewGet, "review.get"},
		{FeatureReview, "review"},
		{FeatureReviewScan, "review-scan"},
		{OpReviewBoot, "review.boot"},
		{OpReviewSync, "review.sync"},
		{FeatureReviewSync, "review-sync"},
		{ReviewDir, "/run/sandpit-review"},
		{ReviewUpperDir, "/run/sandpit-review/upper"},
		{ReviewLowerDir, "/run/sandpit-review/lower"},
		{ReviewPruneName, "review-prune.json"},
		{ReviewFile, "file"},
		{ReviewDirectory, "dir"},
		{ReviewSymlink, "symlink"},
		{ReviewWhiteout, "whiteout"},
		{ReviewOther, "other"},
		{OpBrowserAccept, "browser.accept"},
		{FeatureBrowser, "browser"},
		{OpAgentState, "agent.state"},
		{FeatureAgentState, "agent-state"},
		{AgentStateDir, "/run/sandpit-browser/state"},
		{AgentStateSocket, "/run/sandpit-browser/state/state.sock"},
		{AgentStateCommand, "/run/sandpit-browser/state/sandpit-agent-state"},
		{AgentStateWaiting, "/run/sandpit-browser/state/waiting"},
		{AgentStateEnv, "SANDPIT_AGENT_STATE"},
		{OpAgentFiles, "agent.files"},
		{FeatureAgentFiles, "agent-files"},
		{BrowserSocketDir, "/run/sandpit-browser"},
		{BrowserSocket, "/run/sandpit-browser/browser.sock"},
		{BrowserShim, "/run/sandpit-browser/sandpit-browser"},
		{BootModeExport, "export"},
		{OpLayerExport, "layer.export"},
		{FeatureLayerExport, "layer-export"},
		{NetTransportVsock, "vsock"},
		{OpKitInstall, "kit.install"},
		{OpKitStart, "kit.start"},
		{OpPortReverse, "port.reverse"},
		{FeatureKit, "kit"},
		{FeatureKitConfine, "kit-confine"},
		{FeaturePortReverse, "port-reverse"},
		{KitDir, "/run/sandpit-kit"},
		{KitUserImage, ""},
		{KitUserAgent, "agent"},
		{KitUserRoot, "root"},
		{KitSeccompDefault, "default"},
		{KitSeccompOff, "off"},
		{KitPIDNSChild, "child"},
		{KitPIDNSInitial, "initial"},
		{ReverseTCP, "tcp"},
		{ReverseUDP, "udp"},
		{OpSSHServe, "ssh-server.serve"},
		{FeatureSSHServer, "ssh-server"},
		{SFTPServerName, "sandpit-sftp-server"},
		{FeatureAgentFiles2, "agent-files-2"},
		{FeatureAgentFiles3, "agent-files-3"},
		{OpAgentEnv, "agent.env"},
		{FeatureAgentEnv, "agent-env"},
		{AgentFileRuleDefaults, "defaults"},
		{AgentFileRuleCreate, "create"},
		{AgentFileFormatJSON, "json"},
		{AgentFileFormatTOMLTable, "toml-table"},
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
	if MaxReviewEntries != 200000 || MaxReviewBatch != 1024 || MaxReviewPath != 4096 || MaxReviewName != 255 ||
		MaxReviewGetPaths != 4096 || MaxReviewPrune != 200000 || MaxReviewHashBytes != 16<<30 {
		t.Error("a review limit changed")
	}
	if MaxBrowserURL != 8<<10 || MaxAgentFiles != 8 || MaxAgentFileSize != 64<<10 || MaxAgentFileData != 4<<20 || MaxAgentFileOwned != 16 || MaxAgentFilePath != 256 {
		t.Error("a BROWSER or agent file limit changed")
	}
	if FrameLayerData != 32 || FrameLayerEnd != 33 || MaxLayerData != 256<<10 || MaxLayerData+1 > MaxFrame {
		t.Error("a layer export value changed, or a FrameLayerData frame is larger than MaxFrame")
	}
	if NetVsockPort != 1025 || MaxNetFrame != 1514 {
		t.Error("a vsock network value changed")
	}
	if MaxKitHooks != 64 || MaxKitFiles != 256 || MaxKitFileBytes != 1<<20 || MaxKitConfigBytes != 8<<20 ||
		MaxKitHookOutput != 256<<10 || MaxReverseFrame != 64<<10 || MaxReverseFrame > MaxFwdData {
		t.Error("a kit limit changed, or a reverse datagram does not fit in a FrameFwdData frame")
	}
	if MaxSSHHostKey != 8<<10 || MaxSSHUsers != 4 {
		t.Error("an SSH server limit changed")
	}
	if DefaultAgentUID != 1000 || DefaultAgentGID != 1000 {
		t.Error("the default agent UID or GID changed")
	}
	// The frame types of the streams are all different.
	types := map[byte]string{}
	for name, typ := range map[string]byte{
		"FrameStdin": FrameStdin, "FrameStdout": FrameStdout, "FrameStderr": FrameStderr, "FrameResize": FrameResize,
		"FrameExit": FrameExit, "FrameCloseStdin": FrameCloseStdin, "FrameSignal": FrameSignal,
		"FrameFwdData": FrameFwdData, "FrameFwdCloseWrite": FrameFwdCloseWrite,
		"FrameLayerData": FrameLayerData, "FrameLayerEnd": FrameLayerEnd,
	} {
		if other, ok := types[typ]; ok {
			t.Errorf("%s and %s have the same frame type %d", name, other, typ)
		}
		types[typ] = name
	}
}

// MaxNetFrame is the MTU of the guest link and the Ethernet header. The
// package does not import netconf, so this test checks the value.
func TestMaxNetFrame(t *testing.T) {
	if MaxNetFrame != netconf.MTU+14 {
		t.Fatalf("MaxNetFrame is %d, want netconf.MTU+14 = %d", MaxNetFrame, netconf.MTU+14)
	}
}

// Each new guest folder is a system path of the boot configuration, and
// the folders do not cover each other or an older system path.
func TestNewGuestFolders(t *testing.T) {
	for _, p := range []string{BrowserSocketDir, ReviewDir, KitDir} {
		if !slices.Contains(bootSystemPaths, p) {
			t.Errorf("%s is not a system path of the boot configuration", p)
		}
		for _, sp := range bootSystemPaths {
			if sp != p && (pathWithin(p, sp) || pathWithin(sp, p)) {
				t.Errorf("%s and the system path %s cover each other", p, sp)
			}
		}
	}
	for _, p := range []string{BrowserSocket, BrowserShim} {
		if !pathWithin(p, BrowserSocketDir) {
			t.Errorf("%s is not in %s", p, BrowserSocketDir)
		}
	}
	for _, p := range []string{ReviewUpperDir, ReviewLowerDir} {
		if !pathWithin(p, ReviewDir) {
			t.Errorf("%s is not in %s", p, ReviewDir)
		}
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
		var open BrowserOpen
		_ = ReadJSON(bytes.NewReader(b), &open)
		var batch ReviewBatch
		_ = ReadJSON(bytes.NewReader(b), &batch)
		var end LayerEnd
		_ = ReadJSON(bytes.NewReader(b), &end)
	})
}

// A stop timeout of 0 must reach the guest agent: a request with 0 has no
// timeout, and the guest agent then waits for its default of 10 seconds.
func TestShutdownTimeoutMS(t *testing.T) {
	for _, tt := range []struct {
		in   time.Duration
		want int
	}{
		{0, 1},
		{-time.Second, 1},
		{time.Microsecond, 1},
		{time.Second, 1000},
		{24 * time.Hour, 86400000},
	} {
		if got := ShutdownTimeoutMS(tt.in); got != tt.want {
			t.Errorf("ShutdownTimeoutMS(%v) = %d, want %d", tt.in, got, tt.want)
		}
	}
	b, err := json.Marshal(Request{Op: OpShutdown, TimeoutMS: ShutdownTimeoutMS(0)})
	if err != nil || !strings.Contains(string(b), `"timeout_ms":1`) {
		t.Errorf("the request with a timeout of 0 is %s, %v", b, err)
	}
}
