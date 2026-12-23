package kits

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
)

// grantDigest returns a valid digest that depends on s.
func grantDigest(s string) string { return digest.FromString(s).String() }

// testGrant returns a valid grant for the registry references refs, with
// the surface s.
func testGrant(t testing.TB, s spec.Surface, refs ...string) Grant {
	t.Helper()
	id, err := IdentityOf(refs)
	if err != nil {
		t.Fatal(err)
	}
	g := Grant{ID: id.ID(), Identity: id.String(), Surface: s,
		ApprovedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	for _, r := range refs {
		g.Kits = append(g.Kits, GrantKit{Reference: r, Digest: grantDigest(r)})
	}
	sortGrantKits(g.Kits)
	return g
}

// newTestStore returns a grant store in a new folder with a fixed clock.
func newTestStore(t testing.TB) *GrantStore {
	t.Helper()
	s := NewGrantStore(filepath.Join(t.TempDir(), "config", "kit-grants.json"))
	s.now = func() time.Time { return time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC) }
	return s
}

func TestKitIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "web")
	d := grantDigest("kit")
	tests := []struct {
		ref, want string
	}{
		{"example.com/kits/agent:1", "example.com/kits/agent"},
		{"example.com/kits/agent:2", "example.com/kits/agent"},
		{"example.com/kits/agent@" + d, "example.com/kits/agent"},
		{"alpine", "docker.io/library/alpine"},
		{"acme/kit:latest", "docker.io/acme/kit"},
		{PrefixLayout + dir, PrefixLayout + dir},
		{PrefixLayout + dir + ":1.0", PrefixLayout + dir},
	}
	for _, tc := range tests {
		got, err := KitIdentity(tc.ref)
		if err != nil {
			t.Errorf("KitIdentity(%q): %v", tc.ref, err)
			continue
		}
		if got != tc.want {
			t.Errorf("KitIdentity(%q) = %q, want %q", tc.ref, got, tc.want)
		}
	}
	for _, ref := range []string{"", "./kit", dir, "Not Valid!", "docker-archive:/x.tar"} {
		if _, err := KitIdentity(ref); err == nil {
			t.Errorf("KitIdentity(%q) gives no error", ref)
		}
	}
	_, err := KitIdentity("./kit")
	wantReason(t, err, ReasonInvalid, "sandpit kit build")
}

func TestGrantIdentity(t *testing.T) {
	a, err := IdentityOf([]string{toolsRef, agentRef})
	if err != nil {
		t.Fatal(err)
	}
	b, err := IdentityOf([]string{"example.com/kits/agent:2", "example.com/kits/tools@" + grantDigest("t")})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"example.com/kits/agent", "example.com/kits/tools"}; !slices.Equal(a.Kits, want) {
		t.Errorf("identities %q, want %q", a.Kits, want)
	}
	if a.String() != "example.com/kits/agent + example.com/kits/tools" {
		t.Errorf("String() = %q", a.String())
	}
	if !regexp.MustCompile(`^[0-9a-f]{12}$`).MatchString(a.ID()) {
		t.Errorf("ID() = %q, want 12 hex digits", a.ID())
	}
	// A new tag or digest of the same kits has the same identity.
	if a.ID() != b.ID() {
		t.Errorf("IDs %q and %q differ for the same repositories", a.ID(), b.ID())
	}
	one, err := IdentityOf([]string{agentRef})
	if err != nil {
		t.Fatal(err)
	}
	if one.ID() == a.ID() {
		t.Error("one kit and two kits have the same ID")
	}
	// The ID keeps apart two sets with the same display text.
	x := GrantIdentity{Kits: []string{"a" + identitySeparator + "b"}}
	y := GrantIdentity{Kits: []string{"a", "b"}}
	if x.String() != y.String() || x.ID() == y.ID() {
		t.Errorf("identities %q and %q: IDs %s and %s", x, y, x.ID(), y.ID())
	}

	_, err = IdentityOf(nil)
	wantReason(t, err, ReasonInvalid, "no kit")
	_, err = IdentityOf([]string{agentRef, "example.com/kits/agent:2"})
	wantReason(t, err, ReasonInvalid, "two kits")
	_, err = IdentityOf([]string{agentRef, "./kit"})
	wantReason(t, err, ReasonInvalid, "folder")
	many := make([]string, MaxKits+1)
	for i := range many {
		many[i] = fmt.Sprintf("example.com/kits/k%d:1", i)
	}
	_, err = IdentityOf(many)
	wantReason(t, err, ReasonInvalid, "limit")
	if _, err := IdentityOf(many[:MaxKits]); err != nil {
		t.Errorf("IdentityOf(%d kits): %v", MaxKits, err)
	}
	_, err = CompositionIdentity(nil)
	wantReason(t, err, ReasonInvalid)
}

// baseSurface is the granted surface of the widening matrix.
func baseSurface() spec.Surface {
	return spec.Surface{
		NetworkInstallAllow: []string{"registry.npmjs.org"},
		NetworkRuntimeAllow: []string{"api.example.com", "github.com"},
		NetworkRuntimeDeny:  []string{"telemetry.example.com"},
		CredentialsRuntime:  []string{"github"},
		StoragePaths:        []string{"/data"},
		HostMountPaths:      []string{"/home/user/src"},
		Ports:               []string{"8080/tcp"},
		Services:            []string{"git-identity@1"},
	}
}

func TestGrantWideningMatrix(t *testing.T) {
	g := testGrant(t, baseSurface(), agentRef)
	change := func(f func(*spec.Surface)) spec.Surface {
		s := cloneSurface(baseSurface())
		f(&s)
		return s
	}
	tests := []struct {
		name      string
		candidate spec.Surface
		want      []string
	}{
		{"same surface", baseSurface(), nil},
		{"narrower surface", change(func(s *spec.Surface) {
			s.NetworkRuntimeAllow = []string{"github.com"}
			s.CredentialsRuntime = nil
			s.Ports = nil
			s.Services = nil
		}), nil},
		{"empty surface", spec.Surface{}, []string{"network.runtime.deny-removed telemetry.example.com"}},
		{"extra deny", change(func(s *spec.Surface) {
			s.NetworkRuntimeDeny = append(s.NetworkRuntimeDeny, "ads.example.com")
		}), nil},
		{"new install host", change(func(s *spec.Surface) {
			s.NetworkInstallAllow = append(s.NetworkInstallAllow, "pypi.org")
		}), []string{"network.install.allow pypi.org"}},
		{"new runtime host", change(func(s *spec.Surface) {
			s.NetworkRuntimeAllow = append(s.NetworkRuntimeAllow, "*.example.org")
		}), []string{"network.runtime.allow *.example.org"}},
		{"deny removed", change(func(s *spec.Surface) {
			s.NetworkRuntimeDeny = nil
		}), []string{"network.runtime.deny-removed telemetry.example.com"}},
		{"new HTTP rule", change(func(s *spec.Surface) {
			s.NetworkRuntimeHTTPAllow = []string{"github.com GET /api/*"}
		}), []string{"network.runtime.http.allow github.com GET /api/*"}},
		{"new credential", change(func(s *spec.Surface) {
			s.CredentialsRuntime = append(s.CredentialsRuntime, "openai")
		}), []string{"credentials.runtime openai"}},
		{"install credential", change(func(s *spec.Surface) {
			s.CredentialsInstall = []string{"npm"}
		}), []string{"credentials.install npm"}},
		{"ssh agent", change(func(s *spec.Surface) {
			s.SSHAgent = []string{"*"}
		}), []string{"ssh-agent *"}},
		{"new volume", change(func(s *spec.Surface) {
			s.StoragePaths = append(s.StoragePaths, "/cache")
		}), []string{"storage /cache"}},
		{"new host mount", change(func(s *spec.Surface) {
			s.HostMountPaths = append(s.HostMountPaths, "/etc")
		}), []string{"host-mount /etc"}},
		{"new port", change(func(s *spec.Surface) {
			s.Ports = append(s.Ports, "9090/tcp")
		}), []string{"ports 9090/tcp"}},
		{"host port", change(func(s *spec.Surface) {
			s.HostPorts = []string{"5432"}
		}), []string{"hostPorts 5432"}},
		{"privileged", change(func(s *spec.Surface) {
			s.Privileged = true
		}), []string{"privileged requests privileged execution"}},
		{"new service type", change(func(s *spec.Surface) {
			s.Services = append(s.Services, "dockerd@1")
		}), []string{"services dockerd@1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, w := range g.Widenings(tc.candidate) {
				got = append(got, w.Category+" "+w.Detail)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("widenings\n got %q\nwant %q", got, tc.want)
			}
		})
	}

	// A grant with the HTTP rule covers it.
	withHTTP := cloneSurface(baseSurface())
	withHTTP.NetworkRuntimeHTTPAllow = []string{"github.com GET /api/*"}
	gh := testGrant(t, withHTTP, agentRef)
	if w := gh.Widenings(withHTTP); len(w) != 0 {
		t.Errorf("a grant with the HTTP rule gives %+v", w)
	}

	// A nil grant covers nothing.
	var none *Grant
	if n := len(none.Widenings(baseSurface())); n != 8 {
		t.Errorf("a nil grant gives %d widenings, want 8", n)
	}
	if none.SurfacePtr() != nil {
		t.Error("SurfacePtr of a nil grant is not nil")
	}
	// SurfacePtr returns a copy.
	p := g.SurfacePtr()
	p.Ports[0] = "1/tcp"
	if g.Surface.Ports[0] != "8080/tcp" {
		t.Error("SurfacePtr shares the lists of the grant")
	}
}

// TestGrantNewDigest checks the grant rules with real compositions: a new
// digest of a kit with the same or a narrower surface needs no approval,
// and a new digest with a wider surface does.
func TestGrantNewDigest(t *testing.T) {
	withClaims(t, planClaims...)
	store := newTestStore(t)

	v1 := newMemSource()
	v1.add(t, agentRef, kitSpec{desc: webKit()})
	c1 := composeKits(t, v1, []RefArgs{{Ref: agentRef}})
	g, err := NewGrant(c1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(g); err != nil {
		t.Fatal(err)
	}

	plan := func(c *Composition) *Plan {
		t.Helper()
		got, err := store.For(c)
		if err != nil {
			t.Fatal(err)
		}
		p, err := NewPlan(PlanInput{Composition: c, Grant: got.SurfacePtr()})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := plan(c1); p.NeedsApproval() {
		t.Errorf("the granted kit needs approval: %q", kinds(p.Widenings))
	}

	// A new version under another tag: same repository, new digest, a
	// narrower surface.
	narrow := webKit()
	narrow.DisplayName = "Test workload v2"
	narrow.Capabilities = narrow.Capabilities[:2]
	v2 := newMemSource()
	v2.add(t, "example.com/kits/agent:2", kitSpec{desc: narrow})
	c2 := composeKits(t, v2, []RefArgs{{Ref: "example.com/kits/agent:2"}})
	if c2.Kits[0].Digest == c1.Kits[0].Digest {
		t.Fatal("the new version has the same digest")
	}
	if p := plan(c2); p.NeedsApproval() {
		t.Errorf("a narrower new version needs approval: %q", kinds(p.Widenings))
	}

	// A new version with a new host is a widening.
	wide := webKit()
	wide.Capabilities[1] = capability("network-policy@2", map[string]any{
		"install": map[string]any{"allow": []any{"registry.npmjs.org"}},
		"runtime": map[string]any{
			"allow": []any{"github.com", "*.githubusercontent.com", "evil.example.net"},
			"deny":  []any{"telemetry.example.com"},
		},
	})
	v3 := newMemSource()
	v3.add(t, agentRef, kitSpec{desc: wide})
	c3 := composeKits(t, v3, []RefArgs{{Ref: agentRef}})
	p := plan(c3)
	if got := kinds(p.Widenings); !slices.Equal(got, []string{"network.runtime.allow evil.example.net"}) {
		t.Errorf("widenings of a wider new version %q", got)
	}

	// Another set of kits has no grant.
	v4 := newWebSource(t)
	v4.add(t, toolsRef, kitSpec{desc: toolsKit()})
	c4 := composeKits(t, v4, []RefArgs{{Ref: agentRef}, {Ref: toolsRef}})
	if got, err := store.For(c4); err != nil || got != nil {
		t.Errorf("For(another identity) = %v, %v; want nil", got, err)
	}
	if p := plan(c4); !p.NeedsApproval() {
		t.Error("kits without a grant need no approval")
	}
}

func TestNewGrant(t *testing.T) {
	withClaims(t, planClaims...)
	src := newWebSource(t)
	src.add(t, toolsRef, kitSpec{desc: toolsKit()})
	c := composeKits(t, src, []RefArgs{{Ref: toolsRef}, {Ref: agentRef}}, "com.docker.sandbox/port@1", "git-identity@1")
	now := time.Date(2026, 5, 6, 7, 8, 9, 123, time.FixedZone("x", 3600))
	g, err := NewGrant(c, now)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := CompositionIdentity(c)
	if g.ID != id.ID() || g.Identity != "example.com/kits/agent + example.com/kits/tools" {
		t.Errorf("grant ID %q identity %q", g.ID, g.Identity)
	}
	if !g.ApprovedAt.Equal(now.Truncate(time.Second)) || g.ApprovedAt.Location() != time.UTC {
		t.Errorf("ApprovedAt %v", g.ApprovedAt)
	}
	if len(g.Kits) != 2 || g.Kits[0].Reference != agentRef || g.Kits[1].Reference != toolsRef {
		t.Fatalf("kits %+v", g.Kits)
	}
	for _, k := range g.Kits {
		if k.Digest == "" || !strings.HasPrefix(k.Digest, "sha256:") {
			t.Errorf("kit %+v has no digest", k)
		}
	}
	if want := []string{"git-identity@1", "port@1"}; !slices.Equal(g.Rejected, want) {
		t.Errorf("rejected %q, want %q", g.Rejected, want)
	}
	if len(g.Widenings(c.Surface)) != 0 {
		t.Error("a new grant does not cover its own surface")
	}
	if slices.Contains(g.Surface.Ports, "8080/tcp") {
		t.Error("the grant has the port that the user turned off")
	}
	// The grant has its own copy of the surface.
	if len(c.Surface.NetworkRuntimeAllow) > 0 {
		c.Surface.NetworkRuntimeAllow[0] = "changed.example.com"
		if g.Surface.NetworkRuntimeAllow[0] == "changed.example.com" {
			t.Error("the grant shares the surface of the composition")
		}
	}
	want := "example.com/kits/agent@" + g.Kits[0].Digest + " + example.com/kits/tools@" + g.Kits[1].Digest
	if got := g.DisplayIdentity(); got != want {
		t.Errorf("DisplayIdentity() = %q, want %q", got, want)
	}
	if got := DisplayIdentity(CompositionKits(c)); got != want {
		t.Errorf("DisplayIdentity(CompositionKits) = %q, want %q", got, want)
	}
	if CompositionKits(nil) != nil {
		t.Error("CompositionKits(nil) is not nil")
	}

	// A composition without the digest of a kit gives no grant.
	broken := *c
	broken.Kits = broken.Kits[:1]
	_, err = NewGrant(&broken, now)
	wantReason(t, err, ReasonInvalid, "no digest")
	_, err = NewGrant(nil, now)
	wantReason(t, err, ReasonInvalid)
}

func TestGrantStoreRoundTrip(t *testing.T) {
	s := newTestStore(t)
	if got, err := s.List(); err != nil || len(got) != 0 {
		t.Fatalf("List of a new store = %v, %v", got, err)
	}
	if _, err := s.Get("0123456789ab"); !errors.Is(err, ErrGrantNotFound) {
		t.Fatalf("Get of a new store: %v", err)
	}
	if _, err := s.Delete("0123456789ab"); !errors.Is(err, ErrGrantNotFound) {
		t.Fatalf("Delete of a new store: %v", err)
	}
	if _, err := os.Stat(s.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a read makes the grant file")
	}

	g := testGrant(t, baseSurface(), toolsRef, agentRef)
	g.ApprovedAt = time.Time{}
	g.Rejected = []string{"com.docker.sandbox/port@1", "port@1", "kvm@1"}
	stored, err := s.Put(g)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.ApprovedAt.Equal(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)) {
		t.Errorf("ApprovedAt %v, want the time of the clock", stored.ApprovedAt)
	}
	if want := []string{"kvm@1", "port@1"}; !slices.Equal(stored.Rejected, want) {
		t.Errorf("rejected %q, want %q", stored.Rejected, want)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(s.Path())
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("grant file mode %v, want 0600", fi.Mode().Perm())
		}
		di, err := os.Stat(filepath.Dir(s.Path()))
		if err != nil {
			t.Fatal(err)
		}
		if di.Mode().Perm() != 0o700 {
			t.Errorf("folder mode %v, want 0700", di.Mode().Perm())
		}
	}

	// Another store on the same file reads the same grant.
	other := NewGrantStore(s.Path())
	got, err := other.Get(stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !grantsEqual(got, stored) {
		t.Errorf("read back\n got %+v\nwant %+v", got, stored)
	}
	id, _ := IdentityOf([]string{agentRef, toolsRef})
	if l, err := other.Lookup(id); err != nil || l == nil || l.ID != stored.ID {
		t.Errorf("Lookup = %v, %v", l, err)
	}
	none, _ := IdentityOf([]string{agentRef})
	if l, err := other.Lookup(none); err != nil || l != nil {
		t.Errorf("Lookup of another identity = %v, %v", l, err)
	}
	// A change to a returned grant does not change the store.
	got.Surface.Ports[0] = "1/tcp"
	again, _ := other.Get(stored.ID)
	if again.Surface.Ports[0] != "8080/tcp" {
		t.Error("Get shares the lists of the store")
	}

	// A Put with the same identity replaces the grant.
	g2 := testGrant(t, spec.Surface{Ports: []string{"9090/tcp"}}, "example.com/kits/agent:7", toolsRef)
	if _, err := s.Put(g2); err != nil {
		t.Fatal(err)
	}
	second := testGrant(t, spec.Surface{}, cacheRef)
	if _, err := s.Put(second); err != nil {
		t.Fatal(err)
	}
	list, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Identity > list[1].Identity {
		t.Fatalf("list %+v", list)
	}
	if list[0].ID != stored.ID || !slices.Equal(list[0].Surface.Ports, []string{"9090/tcp"}) ||
		list[0].Kits[0].Reference != "example.com/kits/agent:7" {
		t.Errorf("the grant is not replaced: %+v", list[0])
	}

	old, err := s.Delete(stored.ID)
	if err != nil || old.ID != stored.ID {
		t.Fatalf("Delete = %+v, %v", old, err)
	}
	if _, err := s.Get(stored.ID); !errors.Is(err, ErrGrantNotFound) {
		t.Errorf("Get after Delete: %v", err)
	}
	if list, _ := s.List(); len(list) != 1 || list[0].ID != second.ID {
		t.Errorf("list after Delete %+v", list)
	}

	// Put refuses a grant that is not valid and keeps the file.
	bad := []func(*Grant){
		func(g *Grant) { g.ID = "000000000000" },
		func(g *Grant) { g.Identity = "other" },
		func(g *Grant) { g.Kits = nil },
		func(g *Grant) { g.Kits[0].Digest = "sha256:abc" },
		func(g *Grant) { g.Kits[0].Digest = "md5:" + strings.Repeat("0", 32) },
		func(g *Grant) { g.Kits[0].Reference = "./kit" },
		func(g *Grant) { g.Rejected = []string{"not a type"} },
		func(g *Grant) { g.Surface.Ports = []string{"bad\x00"} },
		func(g *Grant) { g.Surface.Ports = []string{"\xff"} },
		func(g *Grant) { g.Surface.Ports = []string{strings.Repeat("a", maxGrantEntry+1)} },
		func(g *Grant) { g.Surface.Ports = make([]string, MaxSurfaceEntries+1) },
		func(g *Grant) { g.Rejected = make([]string, MaxRejects+1) },
	}
	before, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range bad {
		g := testGrant(t, baseSurface(), agentRef)
		f(&g)
		if _, err := s.Put(g); err == nil {
			t.Errorf("bad grant %d: Put gives no error", i)
		} else if reasonOf(err) == "" {
			t.Errorf("bad grant %d: error %v has no reason", i, err)
		}
	}
	after, _ := os.ReadFile(s.Path())
	if !bytes.Equal(before, after) {
		t.Error("a refused Put changes the file")
	}
}

// grantsEqual compares two grants through their JSON form.
func grantsEqual(a, b Grant) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}

// writeGrants writes a grant file with grants.
func writeGrants(t testing.TB, path string, grants []Grant) {
	t.Helper()
	data, err := encodeGrants(grants)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGrantStoreMaxGrants(t *testing.T) {
	s := newTestStore(t)
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	grants := make([]Grant, MaxGrants)
	for i := range grants {
		grants[i] = testGrant(t, spec.Surface{}, fmt.Sprintf("example.com/kits/k%04d:1", i))
		grants[i].ApprovedAt = start.Add(time.Duration(i) * time.Minute)
	}
	// The oldest grant is in the middle of the file.
	grants[500].ApprovedAt = start.Add(-time.Hour)
	writeGrants(t, s.Path(), grants)

	list, err := s.List()
	if err != nil || len(list) != MaxGrants {
		t.Fatalf("List: %d grants, %v", len(list), err)
	}
	extra := testGrant(t, spec.Surface{}, "example.com/kits/new:1")
	if _, err := s.Put(extra); err != nil {
		t.Fatal(err)
	}
	list, err = s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != MaxGrants {
		t.Errorf("%d grants after Put, want %d", len(list), MaxGrants)
	}
	if _, err := s.Get(grants[500].ID); !errors.Is(err, ErrGrantNotFound) {
		t.Error("Put keeps the oldest grant of a full store")
	}
	if _, err := s.Get(extra.ID); err != nil {
		t.Errorf("Put loses the new grant: %v", err)
	}
	// A replace in a full store removes nothing.
	again := testGrant(t, spec.Surface{Ports: []string{"1/tcp"}}, "example.com/kits/k0000:2")
	if _, err := s.Put(again); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(); len(list) != MaxGrants {
		t.Errorf("%d grants after a replace", len(list))
	}
	if _, err := s.Get(grants[1].ID); err != nil {
		t.Errorf("a replace removes another grant: %v", err)
	}

	// A file with too many grants is not valid.
	tooMany := append(grants, testGrant(t, spec.Surface{}, "example.com/kits/extra:1"))
	writeGrants(t, s.Path(), tooMany)
	if _, err := s.List(); !errors.Is(err, ErrGrantFile) || !strings.Contains(err.Error(), "limit") {
		t.Errorf("List of %d grants: %v", len(tooMany), err)
	}
}

// bigSurface returns a surface of about n bytes.
func bigSurface(tag string, n int) spec.Surface {
	const entry = 4000
	var s spec.Surface
	for i := 0; i*entry < n; i++ {
		s.HostMountPaths = append(s.HostMountPaths, fmt.Sprintf("/%s/%d/%s", tag, i, strings.Repeat("x", entry)))
	}
	return s
}

func TestGrantStoreFileSize(t *testing.T) {
	s := newTestStore(t)
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	// Three grants of about 1.2 MiB each.
	var ids []string
	for i := range 3 {
		g := testGrant(t, bigSurface(fmt.Sprint(i), 1200<<10), fmt.Sprintf("example.com/kits/big%d:1", i))
		g.ApprovedAt = start.Add(time.Duration(i) * time.Hour)
		if _, err := s.Put(g); err != nil {
			t.Fatalf("Put %d: %v", i, err)
		}
		ids = append(ids, g.ID)
	}
	// The fourth grant makes the file too large: the oldest goes.
	g := testGrant(t, bigSurface("new", 1200<<10), "example.com/kits/big3:1")
	if _, err := s.Put(g); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ids[0]); !errors.Is(err, ErrGrantNotFound) {
		t.Error("Put keeps the oldest grant of a full file")
	}
	for _, id := range append(ids[1:], g.ID) {
		if _, err := s.Get(id); err != nil {
			t.Errorf("grant %s: %v", id, err)
		}
	}
	fi, err := os.Stat(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > MaxGrantFileBytes {
		t.Errorf("file size %d is larger than %d", fi.Size(), MaxGrantFileBytes)
	}

	// One grant that is larger than the file limit gives ReasonTooLarge and
	// keeps the store.
	huge := testGrant(t, bigSurface("huge", MaxGrantFileBytes+1), "example.com/kits/huge:1")
	_, err = s.Put(huge)
	wantReason(t, err, ReasonTooLarge, "limit")
	if list, _ := s.List(); len(list) != 3 {
		t.Errorf("%d grants after a refused Put, want 3", len(list))
	}

	// A file that is larger than the limit is not valid.
	if err := os.WriteFile(s.Path(), bytes.Repeat([]byte(" "), MaxGrantFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(); !errors.Is(err, ErrGrantFile) {
		t.Errorf("List of a large file: %v", err)
	}
}

func TestGrantStoreBadFile(t *testing.T) {
	valid := testGrant(t, spec.Surface{CredentialsRuntime: []string{"s3cret-surface-value"}}, agentRef)
	encode := func(v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	grantJSON := func(f func(map[string]any)) string {
		var m map[string]any
		if err := json.Unmarshal([]byte(encode(valid)), &m); err != nil {
			t.Fatal(err)
		}
		f(m)
		return `{"version":1,"grants":[` + encode(m) + `]}`
	}
	tests := map[string]string{
		"not JSON":          "{",
		"a list":            "[]",
		"two values":        `{"version":1,"grants":[]} {}`,
		"trailing bracket":  `{"version":1,"grants":[]}]`,
		"trailing brace":    `{"version":1,"grants":[]}}`,
		"unknown field":     `{"version":1,"grants":[],"extra":true}`,
		"no version":        `{"grants":[]}`,
		"version 2":         `{"version":2,"grants":[]}`,
		"duplicate":         `{"version":1,"grants":[` + encode(valid) + "," + encode(valid) + `]}`,
		"unknown grant key": grantJSON(func(m map[string]any) { m["extra"] = 1 }),
		"wrong ID":          grantJSON(func(m map[string]any) { m["id"] = "000000000000" }),
		"wrong identity":    grantJSON(func(m map[string]any) { m["identity"] = "x" }),
		"no time":           grantJSON(func(m map[string]any) { delete(m, "approved_at") }),
		"bad digest":        grantJSON(func(m map[string]any) { m["kits"].([]any)[0].(map[string]any)["digest"] = "sha256:00" }),
		"no kits":           grantJSON(func(m map[string]any) { m["kits"] = []any{} }),
		"bad rejected":      grantJSON(func(m map[string]any) { m["rejected"] = []any{"BAD TYPE"} }),
		"NUL in surface":    grantJSON(func(m map[string]any) { m["surface"].(map[string]any)["ports"] = []any{"a\u0000b"} }),
		"surface type":      grantJSON(func(m map[string]any) { m["surface"] = "s3cret-surface-value" }),
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			if err := writeFileAtomic(s.Path(), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := s.List()
			if !errors.Is(err, ErrGrantFile) {
				t.Fatalf("List: %v; want ErrGrantFile", err)
			}
			if strings.Contains(err.Error(), "s3cret-surface-value") {
				t.Errorf("the error shows a surface value: %v", err)
			}
			if _, err := s.Put(testGrant(t, spec.Surface{}, toolsRef)); !errors.Is(err, ErrGrantFile) {
				t.Errorf("Put on a bad file: %v", err)
			}
			if _, err := s.Lookup(GrantIdentity{Kits: []string{"example.com/kits/agent"}}); !errors.Is(err, ErrGrantFile) {
				t.Errorf("Lookup on a bad file: %v", err)
			}
			got, _ := os.ReadFile(s.Path())
			if string(got) != content {
				t.Error("a call changes a bad file")
			}
		})
	}

	t.Run("empty file", func(t *testing.T) {
		s := newTestStore(t)
		if err := writeFileAtomic(s.Path(), []byte(" \n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if list, err := s.List(); err != nil || len(list) != 0 {
			t.Errorf("List of an empty file = %v, %v", list, err)
		}
	})
	t.Run("folder", func(t *testing.T) {
		s := newTestStore(t)
		if err := os.MkdirAll(s.Path(), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := s.List(); !errors.Is(err, ErrGrantFile) {
			t.Errorf("List of a folder: %v", err)
		}
	})
	t.Run("mode", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows has no file mode bits")
		}
		s := newTestStore(t)
		writeGrants(t, s.Path(), []Grant{valid})
		for _, mode := range []os.FileMode{0o620, 0o602, 0o666} {
			if err := os.Chmod(s.Path(), mode); err != nil {
				t.Fatal(err)
			}
			if _, err := s.List(); !errors.Is(err, ErrGrantFile) || !strings.Contains(err.Error(), "0600") {
				t.Errorf("List of a file with mode %v: %v", mode, err)
			}
		}
		if err := os.Chmod(s.Path(), 0o644); err != nil {
			t.Fatal(err)
		}
		if list, err := s.List(); err != nil || len(list) != 1 {
			t.Errorf("List of a file with mode 0644 = %v, %v", list, err)
		}
	})
}

func TestEncodeGrantsStable(t *testing.T) {
	a := testGrant(t, baseSurface(), agentRef)
	b := testGrant(t, spec.Surface{}, toolsRef)
	x, err := encodeGrants([]Grant{b, a})
	if err != nil {
		t.Fatal(err)
	}
	y, err := encodeGrants([]Grant{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(x, y) {
		t.Error("the encoding depends on the order of the grants")
	}
	empty, err := encodeGrants(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(empty), `"grants": []`) {
		t.Errorf("empty file %s", empty)
	}
	gf, err := parseGrantFile(y)
	if err != nil {
		t.Fatal(err)
	}
	if len(gf.Grants) != 2 || !grantsEqual(gf.Grants[0], a) || !grantsEqual(gf.Grants[1], b) {
		t.Errorf("round trip %+v", gf.Grants)
	}
}

func FuzzGrantStore(f *testing.F) {
	valid := testGrant(f, baseSurface(), agentRef, toolsRef)
	valid.Rejected = []string{"port@1"}
	data, err := encodeGrants([]Grant{valid, testGrant(f, spec.Surface{}, cacheRef)})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(data)
	f.Add([]byte(""))
	f.Add([]byte(`{"version":1,"grants":[]}`))
	f.Add([]byte(`{"version":2,"grants":[]}`))
	f.Add([]byte(`{"version":1,"grants":[{"id":"x"}]}`))
	f.Add(bytes.Replace(data, []byte("8080/tcp"), []byte("8080\u0000"), 1))
	f.Fuzz(func(t *testing.T, data []byte) {
		gf, err := parseGrantFile(data)
		if err != nil {
			if !plainText(err.Error()) {
				t.Errorf("error %q has a control character", err)
			}
			return
		}
		if len(gf.Grants) > MaxGrants {
			t.Fatalf("%d grants", len(gf.Grants))
		}
		// Each grant of a valid file is valid, and the file survives a
		// round trip.
		for i := range gf.Grants {
			if err := gf.Grants[i].check(); err != nil {
				t.Fatalf("grant %d: %v", i, err)
			}
		}
		out, err := encodeGrants(gf.Grants)
		if err != nil {
			t.Fatal(err)
		}
		again, err := parseGrantFile(out)
		if err != nil {
			t.Fatalf("parse of the encoded file: %v", err)
		}
		if len(again.Grants) != len(gf.Grants) {
			t.Fatalf("round trip: %d grants, want %d", len(again.Grants), len(gf.Grants))
		}
		out2, err := encodeGrants(again.Grants)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out, out2) {
			t.Fatal("the encoding is not stable")
		}
		// The store reads the file in the same way.
		if len(data) < 64<<10 {
			s := NewGrantStore(filepath.Join(t.TempDir(), "kit-grants.json"))
			if err := os.WriteFile(s.Path(), data, 0o600); err != nil {
				t.Fatal(err)
			}
			list, err := s.List()
			if err != nil || len(list) != len(gf.Grants) {
				t.Fatalf("List = %d grants, %v", len(list), err)
			}
		}
	})
}
