package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// buildArgsOf returns the arguments of docker build in a build command of
// template build.
func buildArgsOf(t *testing.T, b *builder) []string {
	t.Helper()
	builds := b.builds()
	if len(builds) == 0 {
		t.Fatal("no build")
	}
	last := builds[len(builds)-1]
	if last[2] != dockerBuildScript {
		t.Fatalf("build command %q", last)
	}
	return last[6:]
}

// The second build gets the builder sandbox of the first one, with its
// build cache.
func TestTemplateBuildCache(t *testing.T) {
	h := newHarness(t)
	b, _ := buildSetup(t, h)
	h.mustRun(0, "template", "build", "app")
	h.mustRun(0, "template", "build", "--no-cache", "--pull", "--target", "dev", "app")
	rel := h.srv.BuilderReleases()
	if len(rel) != 2 || rel[0] != rel[1] || rel[0].Keep {
		t.Fatalf("releases %+v, want the same builder two times", rel)
	}
	if got := buildArgsOf(t, b); !slices.Equal(got, []string{"--target", "dev", "--no-cache", "--pull"}) {
		t.Errorf("arguments %q", got)
	}
	// Each build has its own lease. With --pull, the FROM images do not
	// come from the host.
	var leases []string
	var local []bool
	for _, r := range h.srv.RequestsTo("POST", "/v1/sandboxes") {
		var c api.SandboxCreate
		if err := json.Unmarshal(r.Body, &c); err != nil {
			t.Fatal(err)
		}
		leases, local = append(leases, c.Builder.LeaseId), append(local, *c.Builder.LocalImages)
	}
	if leases[0] == leases[1] || !local[0] || local[1] {
		t.Errorf("leases %q, local images %v", leases, local)
	}
}

// The build of another project gets another builder sandbox: the cache
// mounts of the first project must not go into its template.
func TestTemplateBuildCacheOfProject(t *testing.T) {
	h := newHarness(t)
	buildSetup(t, h)
	other := h.workspace("other")
	if err := os.WriteFile(filepath.Join(other, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "template", "build", "app")
	h.mustRun(0, "template", "build", "other")
	h.mustRun(0, "template", "build", "-f", "other/Dockerfile", "app")
	h.mustRun(0, "template", "build", "app")
	rel := h.srv.BuilderReleases()
	if len(rel) != 4 || rel[0] == rel[1] || rel[2] == rel[0] || rel[2] == rel[1] || rel[3] != rel[0] {
		t.Errorf("releases %+v, want one builder for each project", rel)
	}
	key := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	a, b := projectCache(cacheDockerNative, "/a", "b"), projectCache(cacheDockerNative, "/ab")
	if !key.MatchString(a) || a == b || a != projectCache(cacheDockerNative, "/a", "b") {
		t.Errorf("keys %q and %q", a, b)
	}
}

// A kept builder sandbox that does not start costs no build.
func TestTemplateBuildLostBuilder(t *testing.T) {
	h := newHarness(t)
	buildSetup(t, h)
	h.mustRun(0, "template", "build", "app")
	h.srv.Lock()
	h.srv.LoseBuilder = true
	h.srv.Unlock()
	h.mustRun(0, "template", "build", "app")
	if !strings.Contains(h.errs(), "does not start. Making a new one") {
		t.Errorf("stderr %q", h.errs())
	}
	if rel := h.srv.BuilderReleases(); len(rel) != 2 || rel[0] == rel[1] {
		t.Errorf("releases %+v, want two builders", rel)
	}
}

// The CLI renews its lease during a long build. When the lease ends, the
// build ends with a message.
func TestTemplateBuildLease(t *testing.T) {
	h := newHarness(t)
	h.renewEvery = 5 * time.Millisecond
	buildSetup(t, h)
	step := make(chan struct{})
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		if x.Cmd[0] == "sh" && x.Cmd[2] == dockerBuildScript {
			<-step
		}
		return 0
	}
	h.srv.Unlock()
	code := make(chan int, 1)
	go func() { code <- h.run("template", "build", "app") }()
	waitUntil(t, "three renewals", func() bool { return h.srv.LeaseRenewals() >= 3 })
	close(step)
	if c := <-code; c != 0 {
		t.Fatalf("exit %d, stderr %q", c, h.errs())
	}
	n := h.srv.LeaseRenewals()
	time.Sleep(30 * time.Millisecond)
	if m := h.srv.LeaseRenewals(); m != n {
		t.Errorf("%d renewals after the end of the build", m-n)
	}

	// Another build takes the builder away.
	step = make(chan struct{})
	defer close(step)
	go func() { code <- h.run("template", "build", "app") }()
	waitUntil(t, "a renewal", func() bool { return h.srv.LeaseRenewals() > n })
	h.srv.LoseLeases()
	if c := <-code; c != exitSandpit || !strings.Contains(h.errs(), "the CLI did not renew its lease for 60 seconds") {
		t.Errorf("exit %d, stderr %q", c, h.errs())
	}
}

// Ctrl-C and the end of the terminal release the builder sandbox.
func TestTemplateBuildSignals(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, sigTerm, sigHup} {
		if sig == nil {
			continue
		}
		t.Run(sig.String(), func(t *testing.T) {
			h := newHarness(t)
			buildSetup(t, h)
			started, stop := make(chan struct{}), make(chan struct{})
			defer close(stop)
			h.srv.Lock()
			h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
				if x.Cmd[0] == "sh" {
					close(started)
					<-stop
				}
				return 0
			}
			h.srv.Unlock()
			code := make(chan int, 1)
			go func() { code <- h.run("template", "build", "app") }()
			<-started
			if !h.signal(sig) {
				t.Fatalf("the CLI does not listen to %s", sig)
			}
			if c := <-code; c == 0 {
				t.Error("exit 0")
			}
			wantReleased(t, h)
		})
	}
}

// A CLI under nohup goes on after its terminal closes.
func TestCancelSignals(t *testing.T) {
	if sigHup == nil || sigHup == sigTerm {
		t.Skip("this system has no signal of its own for a terminal that closes")
	}
	h := newHarness(t)
	if got := newApp(h.deps()).cancelSignals(); !slices.Equal(got, []os.Signal{os.Interrupt, sigTerm, sigHup}) {
		t.Errorf("signals %v", got)
	}
	h.ignored = []os.Signal{sigHup}
	if got := newApp(h.deps()).cancelSignals(); !slices.Equal(got, []os.Signal{os.Interrupt, sigTerm}) {
		t.Errorf("signals under nohup %v", got)
	}
}

// After a failed build, the CLI names the hosts that the policy blocked.
func TestTemplateBuildBlockedHosts(t *testing.T) {
	h := newHarness(t)
	b, _ := buildSetup(t, h)
	b.code = 1
	h.srv.Lock()
	exec := h.srv.ExecFunc
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		if x.Cmd[0] == "sh" {
			deny := func(host string, rule string) api.NetworkRecord {
				return api.NetworkRecord{Time: time.Now().Add(time.Second), Sandbox: x.Exec.Sandbox, Host: host, Port: 443, Decision: api.NetworkRecordDecisionDeny, RuleId: rule}
			}
			h.srv.Lock()
			old := deny("old.example.com", policy.RulePresetDefault)
			old.Time = time.Now().Add(-time.Hour)
			other := deny("other.example.com", policy.RulePresetDefault)
			other.Sandbox = "another"
			h.srv.LogRecords = []api.NetworkRecord{old, other, deny("dhi.io", policy.RulePresetDefault), deny("dhi.io", policy.RulePresetDefault)}
			h.srv.Unlock()
		}
		return exec(x)
	}
	h.srv.Unlock()
	h.mustRun(exitSandpit, "template", "build", "app")
	if want := "The policy blocked dhi.io. Allow it with: sandpit policy allow network dhi.io\n"; !strings.HasSuffix(h.errs(), want) ||
		!strings.Contains(h.errs(), "docker build failed with exit code 1") {
		t.Errorf("stderr %q, want the end %q", h.errs(), want)
	}
}

func TestBlockedHostsText(t *testing.T) {
	rec := func(host string, port int, rule string) api.NetworkRecord {
		return api.NetworkRecord{Host: host, Port: port, Decision: api.NetworkRecordDecisionDeny, RuleId: rule}
	}
	allowed := rec("ok.example.com", 443, policy.RulePresetDefault)
	allowed.Decision = api.NetworkRecordDecisionAllow
	misuse := rec("evil.example.com", 443, policy.RulePresetDefault)
	misuse.Kind = ptr("credential-misuse")
	many := make([]api.NetworkRecord, 0, 30)
	for i := range 30 {
		many = append(many, rec(fmt.Sprintf("h%d.example.com", i), 443, policy.RulePresetDefault))
	}
	for name, tc := range map[string]struct {
		recs []api.NetworkRecord
		want string
	}{
		"none":    {nil, ""},
		"allowed": {[]api.NetworkRecord{allowed, misuse}, ""},
		"two, one with a port": {[]api.NetworkRecord{rec("a.example.com", 80, policy.RulePresetDefault), rec("a.example.com", 443, policy.RuleApprovalDenied), rec("b.example.com", 5000, policy.RulePresetDefault)},
			"The policy blocked a.example.com, b.example.com:5000. Allow them with: sandpit policy allow network a.example.com b.example.com:5000"},
		// A new allow rule does not change a deny rule.
		"deny rule": {[]api.NetworkRecord{rec("a.example.com", 443, "r-1234")},
			"The policy blocked a.example.com (rule r-1234). To see the records, run: sandpit policy log --decision deny."},
		// The guest gives the host. It must not go into a command.
		"shell text": {[]api.NetworkRecord{rec("$(rm -rf ~).example.com", 443, policy.RulePresetDefault), rec("-x", 443, policy.RulePresetDefault), rec("a\x1b[2Jb", 443, policy.RulePresetDefault)}, ""},
	} {
		got := blockedHostsText(tc.recs)
		if name == "shell text" {
			if strings.Contains(got, "policy allow") || strings.Contains(got, "\x1b") || !strings.Contains(got, "(rule "+policy.RulePresetDefault+")") {
				t.Errorf("%s: %q", name, got)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
	if got := blockedHostsText(many); strings.Count(got, ".example.com") != 2*maxBlockedHosts {
		t.Errorf("many hosts: %q", got)
	}
}

func TestTemplateBuildFlagErrors(t *testing.T) {
	h := newHarness(t)
	buildSetup(t, h)
	for want, args := range map[string][]string{
		"bad --target":        {"--target", "a b", "app"},
		"do not work with":    {"--official", "codex", "--target", "x"},
		"use only the keys":   {"--secret", "id=a,file=s3cr3t", "app"},
		"use id=ID,src=FILE":  {"--secret", "s3cr3t", "app"},
		"is given twice":      {"--secret", "id=a,env=HOME", "--secret", "id=a,env=HOME", "app"},
		"use src or env":      {"--secret", "id=a,src=s3cr3t,env=HOME", "app"},
		"the ID must have":    {"--secret", "id=a b,env=HOME", "app"},
		"type must be":        {"--secret", "id=a,type=s3cr3t", "app"},
		"which is not set":    {"--secret", "id=a,env=NOT_SET", "app"},
		"cannot read the fil": {"--secret", "id=a,src=not-there", "app"},
	} {
		code := h.run(append([]string{"template", "build"}, args...)...)
		if code == 0 || !strings.Contains(h.errs(), want) || strings.Contains(h.errs(), "s3cr3t") {
			t.Errorf("%q: exit %d, stderr %q, want %q", args, code, h.errs(), want)
		}
	}
	if n := builderSandboxes(h); n != 0 {
		t.Errorf("%d builder sandboxes", n)
	}
}
