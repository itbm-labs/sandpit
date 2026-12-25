//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// optionalOp is an optional operation with its feature.
type optionalOp struct {
	op      string
	feature string
	req     guestproto.Request
}

// optionalOps are the optional operations, each with its feature.
var optionalOps = []optionalOp{
	{guestproto.OpPortForward, guestproto.FeaturePortForward, guestproto.Request{GuestPort: 3000}},
	{guestproto.OpSSHAgentAccept, guestproto.FeatureSSHAgent, guestproto.Request{}},
	{guestproto.OpFSEvents, guestproto.FeatureFSEvents, guestproto.Request{Roots: []string{"/tmp"}}},
	{guestproto.OpDiskBuild, guestproto.FeatureDiskBuild, guestproto.Request{Layers: []guestproto.Layer{{MediaType: "m", Size: 1}}}},
	{guestproto.OpReviewList, guestproto.FeatureReview, guestproto.Request{}},
	{guestproto.OpReviewGet, guestproto.FeatureReview, guestproto.Request{Paths: []string{"a"}}},
	{guestproto.OpReviewBoot, guestproto.FeatureReviewScan, guestproto.Request{}},
	{guestproto.OpReviewSync, guestproto.FeatureReviewSync, guestproto.Request{}},
	{guestproto.OpBrowserAccept, guestproto.FeatureBrowser, guestproto.Request{}},
	{guestproto.OpAgentState, guestproto.FeatureAgentState, guestproto.Request{}},
	{guestproto.OpAgentFiles, guestproto.FeatureAgentFiles, guestproto.Request{Files: []guestproto.AgentFile{{Path: "f"}}}},
	{guestproto.OpAgentEnv, guestproto.FeatureAgentEnv, guestproto.Request{}},
	{guestproto.OpAgentConversation, guestproto.FeatureAgentConversation, guestproto.Request{Find: []guestproto.ConversationFind{{Glob: ".claude/*"}}}},
	{guestproto.OpLayerExport, guestproto.FeatureLayerExport, guestproto.Request{Exclude: []string{"/w"}}},
	{guestproto.OpKitInstall, guestproto.FeatureKit, guestproto.Request{}},
	{guestproto.OpKitStart, guestproto.FeatureKit, guestproto.Request{}},
	{guestproto.OpPortReverse, guestproto.FeaturePortReverse, guestproto.Request{Reverse: &guestproto.PortReverse{Proto: guestproto.ReverseTCP, GuestPort: 3000}}},
	{guestproto.OpSSHServe, guestproto.FeatureSSHServer, guestproto.Request{SSH: &guestproto.SSHServe{Users: []string{"agent"}}}},
	{guestproto.OpPortWatch, guestproto.FeaturePortWatch, guestproto.Request{}},
	{guestproto.OpDisplayStatus, guestproto.FeatureDisplay, guestproto.Request{}},
	{guestproto.OpDisplayConnect, guestproto.FeatureDisplay, guestproto.Request{}},
	{guestproto.OpDiskFreeze, guestproto.FeatureDiskFreeze, guestproto.Request{}},
	{guestproto.OpQuiesce, guestproto.FeatureQuiesce, guestproto.Request{}},
}

// flagFeatures are the features of guestproto that have no operation of
// their own. They tell the daemon that the guest agent reads a field.
var flagFeatures = []string{guestproto.FeatureKitConfine, guestproto.FeatureAgentFiles2, guestproto.FeatureAgentFiles3, guestproto.FeatureAgentConfig, guestproto.FeatureKitDockerd, guestproto.FeatureKitContext,
	guestproto.FeatureKitGitIdentity, guestproto.FeatureKitSSHAgent, guestproto.FeatureKitOpenURL, guestproto.FeatureKitSessions, guestproto.FeatureKitClipboard, guestproto.FeatureKitDockerAuth}

// The hello and health answers list the registered features, and only
// features of guestproto. With no feature registered, they list no
// features. They also list the limits.
func TestHelloFeatures(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	for _, op := range []string{guestproto.OpHello, guestproto.OpHealth} {
		resp := g.call(guestproto.Request{Op: op})
		if !slices.Equal(resp.Features, features()) {
			t.Errorf("%s lists the features %q, want %q", op, resp.Features, features())
		}
		for _, f := range resp.Features {
			if !slices.ContainsFunc(optionalOps, func(o optionalOp) bool { return o.feature == f }) && !slices.Contains(flagFeatures, f) {
				t.Errorf("%s lists %q, which is not a feature of guestproto", op, f)
			}
		}
		if len(resp.Limited) != 0 {
			t.Errorf("%s lists the limits %q, want none", op, resp.Limited)
		}
	}

	g.agent.limited.add(guestproto.LimitedDockerNetwork)
	g.agent.limited.add(guestproto.LimitedDockerNetwork)
	for _, op := range []string{guestproto.OpHello, guestproto.OpHealth} {
		resp := g.call(guestproto.Request{Op: op})
		if !slices.Equal(resp.Limited, []string{guestproto.LimitedDockerNetwork}) {
			t.Errorf("%s lists the limits %q, want %q", op, resp.Limited, guestproto.LimitedDockerNetwork)
		}
	}
}

// Each optional operation with no registered feature answers OK false with
// a clear error.
func TestOptionalOpsNotSupported(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	for _, o := range optionalOps {
		if slices.Contains(features(), o.feature) {
			continue // the tests of the feature cover the operation
		}
		req := o.req
		req.Op = o.op
		resp, err := g.client.Call(req)
		want := o.op + " is not supported by this guest agent"
		if err == nil || resp.OK || resp.Error != want || err.Error() != want {
			t.Errorf("%s: got %+v and %v, want OK false and %q", o.op, resp, err, want)
		}
	}
	// The session still works after the refused calls.
	if resp := g.call(guestproto.Request{Op: guestproto.OpHealth}); !resp.OK {
		t.Fatalf("health after the refused calls: %+v", resp)
	}
	if strings.Contains(g.log.String(), "panic") {
		t.Errorf("the agent log has a panic:\n%s", g.log.String())
	}
}

func TestRegisterFeature(t *testing.T) {
	featureMu.Lock()
	saved := slices.Clone(featureNames)
	featureMu.Unlock()
	t.Cleanup(func() {
		featureMu.Lock()
		featureNames = saved
		featureMu.Unlock()
	})

	registerFeature("z-test")
	registerFeature("a-test")
	registerFeature("z-test")
	got := features()
	if !slices.IsSorted(got) || !slices.Contains(got, "a-test") || !slices.Contains(got, "z-test") ||
		len(got) != len(saved)+2 {
		t.Fatalf("features() = %q after registering a-test and z-test", got)
	}
	// The caller cannot change the list.
	got[0] = "changed"
	if slices.Contains(features(), "changed") {
		t.Fatal("features() returns the internal list")
	}
}

func TestLimitedSet(t *testing.T) {
	var l limitedSet
	if l.list() != nil {
		t.Fatalf("an empty set lists %q", l.list())
	}
	l.add("b")
	l.add("")
	l.add("a")
	l.add("b")
	if got := l.list(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("list() = %q, want [a b]", got)
	}
}

// This guest agent registers none of the features of the kits, the
// reverse ports, the SSH server and the second version of the agent
// files: their operations are stubs that answer OK false. The package of
// each feature registers it when the operation works.
func TestNewFeaturesNotRegistered(t *testing.T) {
	for _, f := range []string{
		guestproto.FeatureKit, guestproto.FeatureKitConfine, guestproto.FeaturePortReverse,
		guestproto.FeatureSSHServer, guestproto.FeatureAgentFiles2,
	} {
		if slices.Contains(features(), f) {
			t.Skipf("the feature %s is registered; the tests of the feature cover it", f)
		}
	}
	g := startGuest(t, guestproto.Config{}, nil)
	for _, op := range []string{guestproto.OpHello, guestproto.OpHealth} {
		resp := g.call(guestproto.Request{Op: op})
		for _, f := range resp.Features {
			switch f {
			case guestproto.FeatureKit, guestproto.FeatureKitConfine, guestproto.FeaturePortReverse,
				guestproto.FeatureSSHServer, guestproto.FeatureAgentFiles2:
				t.Errorf("%s lists the feature %q", op, f)
			}
		}
	}
	// The host key of an OpSSHServe request never goes in the log.
	key := "-----BEGIN OPENSSH PRIVATE KEY-----\nTEST-HOST-KEY-VALUE\n-----END OPENSSH PRIVATE KEY-----\n"
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpSSHServe, SSH: &guestproto.SSHServe{HostKey: []byte(key), Users: []string{"agent"}}})
	if err == nil || resp.OK {
		t.Fatalf("OpSSHServe: got %+v and %v, want OK false", resp, err)
	}
	if strings.Contains(g.log.String(), "TEST-HOST-KEY-VALUE") {
		t.Errorf("the agent log has the host key:\n%s", g.log.String())
	}
}

// The boot makes the kit folder with mode 0700, and it stays empty. A
// symbolic link at the path is refused.
func TestBootKitDir(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	waitBoot(t, g)
	dir := sysRoot(g.root).path(guestproto.KitDir)
	fi, err := os.Lstat(dir)
	if err != nil {
		t.Fatalf("the boot made no kit folder: %v", err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Errorf("kit folder mode %v, want a folder with mode 0700", fi.Mode())
	}
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 0 {
		t.Errorf("kit folder entries %v, %v; want none", ents, err)
	}

	// A folder that is there gets mode 0700.
	other := filepath.Join(t.TempDir(), "kit")
	if err := os.Mkdir(other, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := makeKitDir(other); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(other); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v, %v; want 0700", fi.Mode(), err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	if err := makeKitDir(link); err == nil {
		t.Error("makeKitDir took a symbolic link")
	}
}
