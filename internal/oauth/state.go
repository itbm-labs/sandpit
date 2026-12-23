package oauth

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Limits of the placeholder state.
const (
	// Generations is the number of placeholder generations that State
	// keeps for each sandbox and service: the current one and the 2
	// earlier ones. A guest that has an earlier placeholder, for example
	// in a file that it did not read again after a refresh, can still use
	// it.
	Generations = 3
	// maxStateFile is the largest state file that OpenState reads.
	maxStateFile = 64 << 20
	// stateVersion is the format version of the state file.
	stateVersion = 1
)

// stateFile is the JSON form of the state file. It has placeholders, expiry
// times and accounts, never a real token. A placeholder JWT has the header
// and the claims of the real token, but not its signature.
type stateFile struct {
	Version int `json:"version"`
	// Sandboxes maps a sandbox name to its services, and a service to its
	// generations, the current one first.
	Sandboxes map[string]map[string][]generation `json:"sandboxes"`
}

// generation is one set of placeholders.
type generation struct {
	Access    string    `json:"access"`
	Refresh   string    `json:"refresh,omitempty"`
	ID        string    `json:"id,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	Scopes    []string  `json:"scopes,omitempty"`
	Account   Account   `json:"account,omitzero"`
	MintedAt  time.Time `json:"minted_at,omitzero"`
}

func (g generation) tokens() GuestTokens {
	return GuestTokens{
		Access:    g.Access,
		Refresh:   g.Refresh,
		ID:        g.ID,
		ExpiresAt: g.ExpiresAt,
		Scopes:    slices.Clone(g.Scopes),
		Account:   g.Account,
	}
}

// valid tells if a generation from the state file can be used.
func (g generation) valid() bool {
	if g.Access == "" {
		return false
	}
	for _, s := range []string{g.Access, g.Refresh, g.ID} {
		if len(s) > maxPlaceholder || !visibleASCII(s) {
			return false
		}
	}
	return len(g.Scopes) <= maxScopes
}

// maxPlaceholder is the largest placeholder: a placeholder JWT has the
// header and the claims of a real token of at most MaxJWT bytes.
const maxPlaceholder = MaxJWT + 64

// State keeps the placeholders that the daemon gave to the guests, in a
// file of the state folder (paths.OAuthStateFile). For each sandbox and
// service it keeps the current generation and the earlier ones, at most
// Generations. A placeholder works only for its own sandbox and service.
//
// The file has mode 0600, and each change replaces it with an atomic
// rename. A State is safe for use by more than one goroutine.
type State struct {
	path string

	mu   sync.Mutex
	data map[string]map[string][]generation
}

// OpenState reads the state file at path. A missing file gives an empty
// state. With an empty path, the state stays in memory, for tests. The
// state ignores entries with a bad sandbox name, service name or
// placeholder. A file that is not valid JSON or that has an unknown
// version gives an error: move the file away to start with an empty state.
func OpenState(path string) (*State, error) {
	s := &State{path: path, data: make(map[string]map[string][]generation)}
	if path == "" {
		return s, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read OAuth state: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxStateFile+1))
	if err != nil {
		return nil, fmt.Errorf("read OAuth state %s: %w", path, err)
	}
	if len(b) > maxStateFile {
		return nil, fmt.Errorf("read OAuth state %s: the file is larger than %d MiB", path, maxStateFile>>20)
	}
	var sf stateFile
	if err := json.Unmarshal(b, &sf); err != nil {
		return nil, fmt.Errorf("read OAuth state %s: the file is not valid JSON", path)
	}
	if sf.Version != stateVersion {
		return nil, fmt.Errorf("read OAuth state %s: unknown version %d", path, sf.Version)
	}
	for sb, services := range sf.Sandboxes {
		if !secrets.ValidName(sb) {
			continue
		}
		for svc, gens := range services {
			if !secrets.ValidName(svc) {
				continue
			}
			var keep []generation
			for _, g := range gens {
				if g.valid() && len(keep) < Generations {
					g.Account = g.Account.clean()
					keep = append(keep, g)
				}
			}
			if len(keep) == 0 {
				continue
			}
			if s.data[sb] == nil {
				s.data[sb] = make(map[string][]generation)
			}
			s.data[sb][svc] = keep
		}
	}
	return s, nil
}

// errStateName is returned for a bad sandbox or service name.
var errStateName = errors.New("invalid sandbox or service name for the OAuth state")

// Mint makes a new generation of placeholders for the sandbox and the
// service, and saves the state. The placeholders replace the real tokens of
// t: the access token always, the refresh token and the ID token when t has
// them. With p.JWTPlaceholders, a real access or ID token that is a JWT
// gets a placeholder JWT (see PlaceholderJWT). Another access token gets a
// placeholder in the form p.AccessFormat, a refresh token one in the form
// p.RefreshFormat, and another ID token only the random part. The oldest
// generation goes when there are more than Generations.
//
// The new generation is current. On an error, the state does not change.
func (s *State) Mint(sandbox, service string, t Token, p Provider) (GuestTokens, error) {
	return s.mint(sandbox, service, t, p, false)
}

// mint is Mint. With keepRefresh, the new generation keeps the refresh
// placeholder of the current generation, when it has one. A guest refresh
// of a provider with Provider.NoRefreshRotation uses it: the agent can
// keep its first refresh token for all of its refreshes.
func (s *State) mint(sandbox, service string, t Token, p Provider, keepRefresh bool) (GuestTokens, error) {
	if !secrets.ValidName(sandbox) || !secrets.ValidName(service) {
		return GuestTokens{}, errStateName
	}
	if err := t.Validate(); err != nil {
		return GuestTokens{}, err
	}
	g := generation{
		ExpiresAt: t.ExpiresAt.UTC(),
		Scopes:    slices.Clone(t.Scopes),
		Account:   t.Account,
		MintedAt:  time.Now().UTC(),
	}
	g.Access = placeholderFor(t.AccessToken, p.AccessFormat, p.JWTPlaceholders)
	if t.RefreshToken != "" {
		g.Refresh = placeholder(p.RefreshFormat)
	}
	if t.IDToken != "" {
		g.ID = placeholderFor(t.IDToken, "%s", p.JWTPlaceholders)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	services := s.data[sandbox]
	old := services[service]
	if keepRefresh && g.Refresh != "" && len(old) > 0 && old[0].Refresh != "" {
		g.Refresh = old[0].Refresh
	}
	gens := append([]generation{g}, old...)
	if len(gens) > Generations {
		gens = gens[:Generations]
	}
	if services == nil {
		services = make(map[string][]generation)
		s.data[sandbox] = services
	}
	services[service] = gens
	if err := s.saveLocked(); err != nil {
		if old == nil {
			delete(services, service)
			if len(services) == 0 {
				delete(s.data, sandbox)
			}
		} else {
			services[service] = old
		}
		return GuestTokens{}, err
	}
	return g.tokens(), nil
}

// placeholderFor returns a placeholder for a real token: a placeholder JWT
// when jwt is true and the token is a JWT, else a placeholder in the form
// f.
func placeholderFor(real, f string, jwt bool) string {
	if jwt {
		if ph, err := PlaceholderJWT(real); err == nil {
			return ph
		}
	}
	return placeholder(f)
}

// Current returns the current generation of the sandbox and the service.
func (s *State) Current(sandbox, service string) (GuestTokens, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	gens := s.data[sandbox][service]
	if len(gens) == 0 {
		return GuestTokens{}, false
	}
	return gens[0].tokens(), true
}

// Lookup tells if the placeholder belongs to the sandbox and the service,
// in any generation that the state keeps, and which token it stands for.
func (s *State) Lookup(sandbox, service, placeholder string) (TokenKind, bool) {
	if placeholder == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var kind TokenKind
	found := false
	// Compare each placeholder in full and in the same time, so that the
	// time of a lookup does not tell how much of a guess is right.
	for _, g := range s.data[sandbox][service] {
		for _, c := range []struct {
			v string
			k TokenKind
		}{{g.Access, TokenAccess}, {g.Refresh, TokenRefresh}, {g.ID, TokenID}} {
			if c.v != "" && subtle.ConstantTimeCompare([]byte(c.v), []byte(placeholder)) == 1 && !found {
				kind, found = c.k, true
			}
		}
	}
	return kind, found
}

// Known returns each placeholder of the sandbox and the service, of all the
// generations that the state keeps.
func (s *State) Known(sandbox, service string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return placeholdersOf(s.data[sandbox][service])
}

// KnownSandbox returns each placeholder of the sandbox, of all services
// and generations, sorted.
func (s *State) KnownSandbox(sandbox string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, gens := range s.data[sandbox] {
		out = append(out, placeholdersOf(gens)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// KnownAll returns each placeholder of all sandboxes, services and
// generations, sorted. A template save uses it to find placeholders in the
// files of a sandbox.
func (s *State) KnownAll() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, services := range s.data {
		for _, gens := range services {
			out = append(out, placeholdersOf(gens)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Services returns the services that have placeholders in the sandbox,
// sorted.
func (s *State) Services(sandbox string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.data[sandbox]))
	for svc := range s.data[sandbox] {
		out = append(out, svc)
	}
	slices.Sort(out)
	return out
}

func placeholdersOf(gens []generation) []string {
	out := make([]string, 0, 3*len(gens))
	for _, g := range gens {
		for _, v := range []string{g.Access, g.Refresh, g.ID} {
			if v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

// Forget removes all placeholders of the sandbox and saves the state. The
// sandbox manager calls it when it removes a sandbox.
func (s *State) Forget(sandbox string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.data[sandbox]
	if !ok {
		return nil
	}
	delete(s.data, sandbox)
	if err := s.saveLocked(); err != nil {
		s.data[sandbox] = old
		return err
	}
	return nil
}

// ForgetService removes the placeholders of one service of the sandbox and
// saves the state, for example after a logout or the removal of the
// secret.
func (s *State) ForgetService(sandbox, service string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	services := s.data[sandbox]
	old, ok := services[service]
	if !ok {
		return nil
	}
	delete(services, service)
	if len(services) == 0 {
		delete(s.data, sandbox)
	}
	if err := s.saveLocked(); err != nil {
		if s.data[sandbox] == nil {
			s.data[sandbox] = services
		}
		services[service] = old
		return err
	}
	return nil
}

// saveLocked writes the state file. The caller holds s.mu.
func (s *State) saveLocked() error {
	if s.path == "" {
		return nil
	}
	sf := stateFile{Version: stateVersion, Sandboxes: s.data}
	b, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return fmt.Errorf("write OAuth state: %w", err)
	}
	b = append(b, '\n')
	if err := writeFileAtomic(s.path, b, 0o600); err != nil {
		return fmt.Errorf("write OAuth state %s: %w", s.path, err)
	}
	return nil
}

// writeFileAtomic writes data to path through a temporary file in the same
// folder and a rename. It makes the folder with mode 0700 if necessary.
// The file gets the mode perm whatever the umask is.
func writeFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make folder %s: %w", dir, err)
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
	// CreateTemp makes the file with mode 0600. Set the final mode before
	// the data goes in, so that a wider mode never shows the data.
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := io.Copy(f, bytes.NewReader(data)); err != nil {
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
