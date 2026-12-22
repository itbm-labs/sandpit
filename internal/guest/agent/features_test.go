//go:build linux

package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm/sandpit/internal/guestproto"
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
	{guestproto.OpBrowserAccept, guestproto.FeatureBrowser, guestproto.Request{}},
	{guestproto.OpAgentFiles, guestproto.FeatureAgentFiles, guestproto.Request{Files: []guestproto.AgentFile{{Path: "f"}}}},
	{guestproto.OpLayerExport, guestproto.FeatureLayerExport, guestproto.Request{Exclude: []string{"/w"}}},
}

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
			if !slices.ContainsFunc(optionalOps, func(o optionalOp) bool { return o.feature == f }) {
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
