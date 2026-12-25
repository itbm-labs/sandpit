package kits

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
)

// Limits of the grant store.
const (
	// MaxGrants is the largest number of grants in the store. When Put
	// adds a grant to a full store, it removes the grant that the user
	// approved first.
	MaxGrants = 1000
	// MaxGrantFileBytes is the largest grant file that a GrantStore reads
	// or writes. When a Put would make the file larger, it removes the
	// oldest grants. A single grant that is larger gives ReasonTooLarge.
	MaxGrantFileBytes = 4 << 20
	// maxGrantEntry is the longest entry of a surface in a grant, in
	// bytes.
	maxGrantEntry = 8 << 10
	// grantFileVersion is the version of the grant file.
	grantFileVersion = 1
	// grantIDLen is the number of hex digits of a grant ID.
	grantIDLen = 12
	// identitySeparator joins the kit identities in GrantIdentity.String.
	identitySeparator = " + "
)

// ErrGrantNotFound is the error for a grant ID that the store does not
// have.
var ErrGrantNotFound = errors.New("no kit grant has this ID")

// ErrGrantFile wraps each error of a grant file that is not valid. The
// file must not be trusted then: remove it, and approve the kits again.
var ErrGrantFile = errors.New("the kit grant file is not valid")

// GrantIdentity is the identity of the kits of a composition. A grant
// applies to a composition with the same identity. The identity of a kit
// (KitIdentity) is its repository, without a tag or a digest, so a new
// version of a kit has the same identity: the store compares the surface
// of the new version with the grant.
type GrantIdentity struct {
	// Kits are the identities of the kits, sorted and without
	// duplicates.
	Kits []string
}

// String returns the kit identities joined with " + ". It is for display
// only: compare identities with ID.
func (i GrantIdentity) String() string { return strings.Join(i.Kits, identitySeparator) }

// ID returns the grant ID of the identity: the first 12 hex digits of the
// SHA-256 of the identities as a JSON list. The JSON form keeps two sets of
// kits apart even when a folder name holds the separator of String.
func (i GrantIdentity) ID() string {
	data, _ := json.Marshal(i.Kits)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:grantIDLen]
}

// KitIdentity returns the identity of one kit reference. For a registry
// reference, it is the repository, for example "docker.io/acme/kit". For
// an OCI layout, it is "oci-layout:" and the absolute folder, without the
// tag. A kit folder has no identity before the build, so it gives an
// error.
func KitIdentity(ref string) (string, error) {
	r, err := ParseRef(ref)
	if err != nil {
		return "", err
	}
	switch r.Kind {
	case RefRegistry:
		return r.Repository, nil
	case RefLayout:
		return PrefixLayout + r.Dir, nil
	}
	return "", errorf(ReasonInvalid, "the kit %q is a folder; build it first with: sandpit kit build %s", r.Raw, r.Raw)
}

// IdentityOf returns the identity of the kits refs. It refuses an empty
// list, more than MaxKits references, a kit folder, and two references
// with the same identity.
func IdentityOf(refs []string) (GrantIdentity, error) {
	if len(refs) == 0 {
		return GrantIdentity{}, errorf(ReasonInvalid, "no kit is given")
	}
	if len(refs) > MaxKits {
		return GrantIdentity{}, errorf(ReasonInvalid, "%d kits are given; the limit is %d", len(refs), MaxKits)
	}
	ids := make([]string, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		id, err := KitIdentity(ref)
		if err != nil {
			return GrantIdentity{}, err
		}
		if seen[id] {
			return GrantIdentity{}, errorf(ReasonInvalid, "two kits have the identity %q", id)
		}
		seen[id] = true
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return GrantIdentity{Kits: ids}, nil
}

// CompositionIdentity returns the identity of the kits of c.
func CompositionIdentity(c *Composition) (GrantIdentity, error) {
	if c == nil {
		return GrantIdentity{}, errorf(ReasonInvalid, "no composition of kits")
	}
	refs := make([]string, len(c.Refs))
	for i, r := range c.Refs {
		refs[i] = r.Ref
	}
	return IdentityOf(refs)
}

// GrantKit is one kit of a grant, as the user approved it.
type GrantKit struct {
	// Reference is the normalised reference of the kit (Ref.Image).
	Reference string `json:"reference"`
	// Digest is the pinned digest of the kit.
	Digest string `json:"digest"`
}

// Grant is the permission surface that the user accepted for a set of
// kits. Its text comes partly from the kits: show it only as escaped text.
type Grant struct {
	// ID is GrantIdentity.ID of the kits.
	ID string `json:"id"`
	// Identity is GrantIdentity.String of the kits, for display.
	Identity string `json:"identity"`
	// Kits are the kits with the digests that the user approved, in the
	// order of the identities.
	Kits []GrantKit `json:"kits"`
	// Surface is the accepted permission surface. It holds the values as
	// the kits gave them, argument values included.
	Surface spec.Surface `json:"surface"`
	// Rejected are the optional capability types that the user turned
	// off, in short form, sorted.
	Rejected []string `json:"rejected,omitempty"`
	// ApprovedAt is the time of the approval, in UTC.
	ApprovedAt time.Time `json:"approved_at"`
}

// NewGrant returns a grant for the kits of c and their surface. The
// rejected types are the types that c turned off. The grant has the time
// now. Store it with GrantStore.Put.
func NewGrant(c *Composition, now time.Time) (Grant, error) {
	id, err := CompositionIdentity(c)
	if err != nil {
		return Grant{}, err
	}
	digests := make(map[string]string, len(c.Kits))
	for _, u := range c.Kits {
		if u != nil {
			digests[u.Reference] = u.Digest
		}
	}
	g := Grant{
		ID:         id.ID(),
		Identity:   id.String(),
		Surface:    cloneSurface(c.Surface),
		ApprovedAt: now.UTC().Truncate(time.Second),
	}
	for _, r := range c.Refs {
		d := digests[r.Ref]
		if d == "" {
			return Grant{}, errorf(ReasonInvalid, "the composition has no digest for kit %q", r.Ref)
		}
		g.Kits = append(g.Kits, GrantKit{Reference: r.Ref, Digest: d})
	}
	g.Rejected, err = normaliseTypes(c.Rejected)
	if err != nil {
		return Grant{}, err
	}
	sortGrantKits(g.Kits)
	if err := g.check(); err != nil {
		return Grant{}, err
	}
	return g, nil
}

// DisplayIdentity returns the kits of g as the user approved them: the
// identity and the digest of each kit, joined with " + ", for example
// "docker.io/acme/kit@sha256:...". Approvals and the API show it.
func (g *Grant) DisplayIdentity() string {
	return DisplayIdentity(g.Kits)
}

// DisplayIdentity returns the identity and the digest of each kit, joined
// with " + ", in the order of the identities. A reference that is not
// valid shows as it is.
func DisplayIdentity(kits []GrantKit) string {
	parts := make([]string, 0, len(kits))
	for _, k := range kits {
		if IsAgentRef(k.Reference) {
			// The template of a built-in agent asks for no permission.
			parts = append(parts, "agent "+AgentOf([]RefArgs{{Ref: k.Reference}}))
			continue
		}
		id, err := KitIdentity(k.Reference)
		if err != nil {
			id = k.Reference
		}
		if k.Digest != "" {
			id += "@" + k.Digest
		}
		parts = append(parts, id)
	}
	slices.Sort(parts)
	return strings.Join(parts, identitySeparator)
}

// CompositionKits returns the kits of c as GrantKit values, in the order
// of the identities. A kit with no digest has an empty Digest.
func CompositionKits(c *Composition) []GrantKit {
	if c == nil {
		return nil
	}
	digests := make(map[string]string, len(c.Kits))
	for _, u := range c.Kits {
		if u != nil {
			digests[u.Reference] = u.Digest
		}
	}
	out := make([]GrantKit, 0, len(c.Refs))
	for _, r := range c.Refs {
		out = append(out, GrantKit{Reference: r.Ref, Digest: digests[r.Ref]})
	}
	sortGrantKits(out)
	return out
}

// Widenings returns each way in which s asks for more than g, in the order
// of spec.DiffWidenings. A nil grant covers nothing, so each entry of s is
// a widening. The same or a narrower surface gives no widening, also from
// a new version of a kit. NewPlan gives the same widenings with the types
// and the warnings of Sandpit.
func (g *Grant) Widenings(s spec.Surface) []spec.Widening {
	var granted spec.Surface
	if g != nil {
		granted = g.Surface
	}
	return spec.DiffWidenings(granted, s)
}

// SurfacePtr returns a pointer to a copy of the surface of g, for
// PlanInput.Grant, or nil for a nil grant.
func (g *Grant) SurfacePtr() *spec.Surface {
	if g == nil {
		return nil
	}
	s := cloneSurface(g.Surface)
	return &s
}

// check checks a grant: the ID and the identity agree with the kits, each
// digest is valid, the rejected types are valid, and the surface is in the
// limits.
func (g *Grant) check() error {
	if len(g.Kits) == 0 {
		return errorf(ReasonInvalid, "the grant has no kit")
	}
	refs := make([]string, len(g.Kits))
	for i, k := range g.Kits {
		refs[i] = k.Reference
		if err := checkDigest(digest.Digest(k.Digest)); err != nil {
			return errorf(ReasonInvalid, "the grant of kit %q: %v", k.Reference, err)
		}
	}
	id, err := IdentityOf(refs)
	if err != nil {
		return err
	}
	if g.ID != id.ID() || g.Identity != id.String() {
		return errorf(ReasonInvalid, "the ID or the identity of the grant does not agree with its kits")
	}
	if g.ApprovedAt.IsZero() {
		return errorf(ReasonInvalid, "the grant has no approval time")
	}
	if len(g.Rejected) > MaxRejects {
		return errorf(ReasonTooLarge, "the grant turns off %d capability types; the limit is %d", len(g.Rejected), MaxRejects)
	}
	for _, t := range g.Rejected {
		if _, err := FullType(t); err != nil {
			return err
		}
	}
	if err := checkSurfaceSize("the grant", g.Surface); err != nil {
		return err
	}
	return checkSurfaceText(g.Surface)
}

// checkSurfaceText refuses a surface entry that is too long, is not valid
// UTF-8 or holds a NUL character.
func checkSurfaceText(s spec.Surface) error {
	for _, l := range surfaceLists(s) {
		for _, e := range l {
			if len(e) > maxGrantEntry || !utf8.ValidString(e) || strings.ContainsRune(e, 0) {
				return errorf(ReasonInvalid, "the grant has a surface entry that is not valid")
			}
		}
	}
	return nil
}

// surfaceLists returns the lists of s.
func surfaceLists(s spec.Surface) [][]string {
	return [][]string{
		s.NetworkInstallAllow, s.NetworkInstallDeny, s.NetworkRuntimeAllow, s.NetworkRuntimeDeny,
		s.NetworkInstallHTTPAllow, s.NetworkInstallHTTPDeny, s.NetworkRuntimeHTTPAllow, s.NetworkRuntimeHTTPDeny,
		s.CredentialsInstall, s.CredentialsRuntime, s.SSHAgent, s.StoragePaths, s.HostMountPaths,
		s.SkillsPaths, s.SkillsWritePaths, s.HostPorts, s.Ports, s.USB, s.Clipboard, s.Services,
	}
}

// cloneSurface returns a deep copy of s.
func cloneSurface(s spec.Surface) spec.Surface {
	c := s
	for _, p := range []*[]string{
		&c.NetworkInstallAllow, &c.NetworkInstallDeny, &c.NetworkRuntimeAllow, &c.NetworkRuntimeDeny,
		&c.NetworkInstallHTTPAllow, &c.NetworkInstallHTTPDeny, &c.NetworkRuntimeHTTPAllow, &c.NetworkRuntimeHTTPDeny,
		&c.CredentialsInstall, &c.CredentialsRuntime, &c.SSHAgent, &c.StoragePaths, &c.HostMountPaths,
		&c.SkillsPaths, &c.SkillsWritePaths, &c.HostPorts, &c.Ports, &c.USB, &c.Clipboard, &c.Services,
	} {
		*p = slices.Clone(*p)
	}
	return c
}

// cloneGrant returns a deep copy of g.
func cloneGrant(g Grant) Grant {
	g.Kits = slices.Clone(g.Kits)
	g.Surface = cloneSurface(g.Surface)
	g.Rejected = slices.Clone(g.Rejected)
	return g
}

// normaliseTypes returns the capability types in short form, sorted and
// without duplicates. It refuses a type that is not valid and more than
// MaxRejects types.
func normaliseTypes(types []string) ([]string, error) {
	if len(types) > MaxRejects {
		return nil, errorf(ReasonTooLarge, "%d capability types are given; the limit is %d", len(types), MaxRejects)
	}
	var out []string
	for _, t := range types {
		full, err := FullType(t)
		if err != nil {
			return nil, err
		}
		out = append(out, ShortType(full))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// sortGrantKits sorts kits by their identity, then by reference.
func sortGrantKits(kits []GrantKit) {
	key := func(k GrantKit) string {
		id, err := KitIdentity(k.Reference)
		if err != nil {
			return k.Reference
		}
		return id
	}
	slices.SortStableFunc(kits, func(a, b GrantKit) int {
		if c := strings.Compare(key(a), key(b)); c != 0 {
			return c
		}
		return strings.Compare(a.Reference, b.Reference)
	})
}

// GrantStore keeps the kit grants in a JSON file, usually
// paths.KitGrantsFile. The file is trust data: it has mode 0600, and each
// change replaces it atomically. The store reads the file at each call, so
// a change by hand applies at once. A GrantStore is safe for concurrent
// use. Two processes that change the file at the same time can lose one
// change: the user then approves the kits again.
type GrantStore struct {
	path string
	now  func() time.Time
	mu   sync.Mutex
}

// grantFile is the format of the grant file.
type grantFile struct {
	Version int     `json:"version"`
	Grants  []Grant `json:"grants"`
}

// NewGrantStore returns the grant store in the file at path. The file is
// made at the first Put.
func NewGrantStore(path string) *GrantStore {
	return &GrantStore{path: path, now: time.Now}
}

// Path returns the path of the grant file.
func (s *GrantStore) Path() string { return s.path }

// List returns the grants, sorted by identity.
func (s *GrantStore) List() ([]Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return nil, err
	}
	out := make([]Grant, len(f.Grants))
	for i, g := range f.Grants {
		out[i] = cloneGrant(g)
	}
	return out, nil
}

// Get returns the grant with the ID id, or ErrGrantNotFound.
func (s *GrantStore) Get(id string) (Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return Grant{}, err
	}
	for _, g := range f.Grants {
		if g.ID == id {
			return cloneGrant(g), nil
		}
	}
	return Grant{}, ErrGrantNotFound
}

// Lookup returns the grant of the identity id, or nil when the store has
// none. An error tells that the grant file is not valid: then no grant
// applies.
func (s *GrantStore) Lookup(id GrantIdentity) (*Grant, error) {
	g, err := s.Get(id.ID())
	if errors.Is(err, ErrGrantNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// For returns the grant of the kits of c, or nil when the store has none.
func (s *GrantStore) For(c *Composition) (*Grant, error) {
	id, err := CompositionIdentity(c)
	if err != nil {
		return nil, err
	}
	return s.Lookup(id)
}

// Put stores g. A grant with the same identity is replaced. Put checks g,
// and sets ApprovedAt to now when it is zero. When the store is full, Put
// removes the oldest grants. It returns the stored grant.
func (s *GrantStore) Put(g Grant) (Grant, error) {
	g = cloneGrant(g)
	if g.ApprovedAt.IsZero() {
		g.ApprovedAt = s.now().UTC().Truncate(time.Second)
	}
	g.ApprovedAt = g.ApprovedAt.UTC()
	rejected, err := normaliseTypes(g.Rejected)
	if err != nil {
		return Grant{}, err
	}
	g.Rejected = rejected
	sortGrantKits(g.Kits)
	if err := g.check(); err != nil {
		return Grant{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return Grant{}, err
	}
	grants := slices.DeleteFunc(f.Grants, func(o Grant) bool { return o.ID == g.ID })
	grants = append(grants, g)
	grants = pruneGrants(grants, g.ID, MaxGrants)
	grants, err = fitGrants(grants, g.ID)
	if err != nil {
		return Grant{}, err
	}
	for {
		data, err := encodeGrants(grants)
		if err != nil {
			return Grant{}, err
		}
		if len(data) <= MaxGrantFileBytes {
			if err := writeFileAtomic(s.path, data, 0o600); err != nil {
				return Grant{}, fmt.Errorf("write the kit grant file: %w", err)
			}
			return cloneGrant(g), nil
		}
		if len(grants) <= 1 {
			return Grant{}, errorf(ReasonTooLarge, "the grant is larger than the limit of the grant file (%d bytes)", MaxGrantFileBytes)
		}
		grants = pruneGrants(grants, g.ID, len(grants)-1)
	}
}

// Delete removes the grant with the ID id and returns it. It returns
// ErrGrantNotFound when the store has no such grant.
func (s *GrantStore) Delete(id string) (Grant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read()
	if err != nil {
		return Grant{}, err
	}
	i := slices.IndexFunc(f.Grants, func(g Grant) bool { return g.ID == id })
	if i < 0 {
		return Grant{}, ErrGrantNotFound
	}
	old := f.Grants[i]
	grants := slices.Delete(f.Grants, i, i+1)
	data, err := encodeGrants(grants)
	if err != nil {
		return Grant{}, err
	}
	if err := writeFileAtomic(s.path, data, 0o600); err != nil {
		return Grant{}, fmt.Errorf("write the kit grant file: %w", err)
	}
	return old, nil
}

// pruneGrants removes the oldest grants, but never the grant keep, until
// grants has at most max grants.
func pruneGrants(grants []Grant, keep string, max int) []Grant {
	for len(grants) > max {
		i := oldestGrant(grants, keep)
		if i < 0 {
			break
		}
		grants = slices.Delete(grants, i, i+1)
	}
	return grants
}

// oldestGrant returns the index of the oldest grant that is not keep, or -1.
// Of two grants with the same time, the grant with the lower ID is older.
func oldestGrant(grants []Grant, keep string) int {
	oldest := -1
	for i, g := range grants {
		if g.ID == keep {
			continue
		}
		if oldest < 0 || g.ApprovedAt.Before(grants[oldest].ApprovedAt) ||
			g.ApprovedAt.Equal(grants[oldest].ApprovedAt) && g.ID < grants[oldest].ID {
			oldest = i
		}
	}
	return oldest
}

// fitGrants removes the oldest grants, but never the grant keep, until the
// encoded size of grants is in MaxGrantFileBytes. It measures each grant
// once, so that a large new grant does not encode the file again for each
// grant that it removes. Put checks the real size after this.
func fitGrants(grants []Grant, keep string) ([]Grant, error) {
	// The size of the file without grants, with some margin.
	const frame = 64
	sizes := make(map[string]int, len(grants))
	total := frame
	for _, g := range grants {
		data, err := json.MarshalIndent(g, "    ", "  ")
		if err != nil {
			return nil, err
		}
		// Four spaces before the grant, and a comma and a newline after it.
		sizes[g.ID] = len(data) + 6
		total += sizes[g.ID]
	}
	for total > MaxGrantFileBytes {
		i := oldestGrant(grants, keep)
		if i < 0 {
			break
		}
		total -= sizes[grants[i].ID]
		grants = slices.Delete(grants, i, i+1)
	}
	return grants, nil
}

// encodeGrants returns the grant file with grants, sorted by identity.
func encodeGrants(grants []Grant) ([]byte, error) {
	sorted := slices.Clone(grants)
	slices.SortFunc(sorted, func(a, b Grant) int {
		if c := strings.Compare(a.Identity, b.Identity); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	if sorted == nil {
		sorted = []Grant{}
	}
	data, err := json.MarshalIndent(grantFile{Version: grantFileVersion, Grants: sorted}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// read reads the grant file. A missing or empty file is an empty store.
func (s *GrantStore) read() (*grantFile, error) {
	f, err := os.Open(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return &grantFile{Version: grantFileVersion}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open the kit grant file: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("open the kit grant file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrGrantFile, s.path)
	}
	// Other users must not be able to add a grant.
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%w: other users can write %s; set its mode to 0600", ErrGrantFile, s.path)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxGrantFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read the kit grant file: %w", err)
	}
	gf, err := parseGrantFile(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v. Remove the file, and approve the kits again", ErrGrantFile, s.path, err)
	}
	return gf, nil
}

// parseGrantFile decodes and checks the content of a grant file. The
// error text is clean and holds no surface value.
func parseGrantFile(data []byte) (*grantFile, error) {
	if len(data) > MaxGrantFileBytes {
		return nil, fmt.Errorf("the file is larger than %d bytes", MaxGrantFileBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return &grantFile{Version: grantFileVersion}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var gf grantFile
	if err := dec.Decode(&gf); err != nil {
		return nil, errors.New("the file is not valid JSON for a grant file")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file has more than one JSON value")
	}
	if gf.Version != grantFileVersion {
		return nil, fmt.Errorf("version %d is not supported", gf.Version)
	}
	if len(gf.Grants) > MaxGrants {
		return nil, fmt.Errorf("the file has %d grants; the limit is %d", len(gf.Grants), MaxGrants)
	}
	ids := make(map[string]bool, len(gf.Grants))
	for i := range gf.Grants {
		g := &gf.Grants[i]
		if err := g.check(); err != nil {
			return nil, fmt.Errorf("grant %d: %v", i+1, err)
		}
		if ids[g.ID] {
			return nil, fmt.Errorf("grant %d: two grants have the same ID", i+1)
		}
		ids[g.ID] = true
		g.ApprovedAt = g.ApprovedAt.UTC()
	}
	return &gf, nil
}

// writeFileAtomic writes data to path through a temporary file in the same
// folder and a rename. It makes the folder with mode 0700 if necessary.
// The file gets the mode perm whatever the umask is.
func writeFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	// Set the final mode before the data goes in, so that a wider mode
	// never shows the data.
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
