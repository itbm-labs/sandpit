// Package mirror is the pull-through registry mirror of the daemon.
//
// Docker Engine in a guest sends its image pulls to the mirror. The gateway
// serves the mirror at registry.sandpit.internal:5000 on the private link of
// each sandbox. The mirror gets each manifest and each blob from the
// registry on the host, and keeps a copy in a cache on the host. The next
// pull of the same image, also from another sandbox, then comes from the
// cache.
//
// The mirror serves these requests (Distribution API, GET and HEAD only):
//
//	/v2/                                      200 {}
//	/v2/<name>/manifests/<tag or digest>?ns=<registry>
//	/v2/<name>/blobs/<digest>?ns=<registry>
//
// A request with no ns value is for Docker Hub. The mirror answers 404 for
// all other paths, so that Docker Engine pulls from the registry itself.
// The mirror uses HTTPS registries only, also for redirects and token
// requests. It also answers 404 for a registry on localhost, on a loopback,
// private, link-local or metadata address, or with a name of the sandbox
// network (*.sandpit.internal).
//
// Answers of the mirror when a request fails:
//
//   - 403 with the Distribution error code DENIED when the policy of the
//     sandbox refuses a host. Docker Engine does not try again.
//   - 404 when the registry answers 401, 403 or 404. Docker Engine then
//     pulls from the registry itself, with the login of the guest if it
//     has one, through the policy of the gateway.
//   - 429 when the registry answers 429.
//   - 502 for other errors, for example a registry that is not available
//     or an answer that breaks a rule of the mirror.
//
// Rules:
//
//   - The mirror is read-only. It never stores a tag. It gets each tag from
//     the registry, and keeps the answer in memory for TagTTL.
//   - The cache is keyed by digest. The mirror checks the SHA-256 digest of
//     each manifest and each blob before it keeps it. It checks the digest
//     again each time it sends a full blob from the cache.
//   - A sandbox gets a manifest or a blob from the cache only when the
//     registry confirmed in the last SourceTTL that the repository of the
//     request has it, and when the policy of the sandbox let the mirror
//     reach that repository in the last TagTTL. Otherwise the mirror sends
//     a HEAD request to the registry first. Thus a sandbox cannot read a
//     private blob through another repository or another registry, and a
//     sandbox with a deny-all policy cannot read the cache.
//   - Each request to a registry goes through the http.RoundTripper that the
//     caller gives to Handler. The gateway gives a transport that checks the
//     policy of the sandbox for each host, also for redirects and token
//     requests. When it refuses a host, it returns a *DeniedError, and the
//     mirror answers 403 DENIED.
//   - With Upstreams, the mirror asks another registry in place of the one
//     of the request. All rules then apply to that registry: the policy, the
//     credentials and the sources of the cache. The guest gets the same
//     content or an error, because a pull with a digest checks it, but a tag
//     means what the other registry says.
//   - The mirror uses the registry credentials of the host user (the
//     Keychain option) when HostCredentials allows it. The guest never sees
//     the credentials or the tokens.
//
// The mirror never puts a header value, a credential, a token or a query
// string in a log, an error or an Access record. The only query value that
// it reads is ns.
package mirror

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/registrymap"
)

// Limits and times of the mirror.
const (
	// DefaultMaxBytes is the cache size when Options.MaxBytes is nil.
	DefaultMaxBytes = 20 << 30
	// MaxManifestBytes is the largest manifest that the mirror reads.
	MaxManifestBytes = 4 << 20
	// MaxBlobBytes is the largest blob that the mirror sends.
	MaxBlobBytes = 16 << 30
	// MinFreeBytes is the free disk space that the mirror keeps. When a
	// cache write would leave less, the mirror sends the data to the guest
	// and does not keep it.
	MinFreeBytes = 2 << 30
	// EvictPercent is the cache size, in percent of the maximum size, that
	// an eviction leaves.
	EvictPercent = 90
	// MaxFetches is the number of requests that the handlers of one sandbox
	// send to registries at the same time.
	MaxFetches = 4
	// TagTTL is the time for which the mirror keeps the digest of a tag in
	// memory, and for which a policy check of a repository counts.
	TagTTL = 30 * time.Second
	// SourceTTL is the time for which an answer of a registry about a
	// repository and a digest counts for the cache.
	SourceTTL = 24 * time.Hour
	// UserAgent is the start of the User-Agent header that the mirror sends
	// to registries.
	UserAgent = "sandpit-mirror"
)

const (
	// evictInterval is the time between two eviction passes.
	evictInterval = time.Hour
	// maxErrText is the longest text from another package in an error.
	maxErrText = 256
)

// Options configures a Mirror.
type Options struct {
	// Dir is the folder of the cache, for example <data>/mirror. Open makes
	// it when it does not exist.
	Dir string
	// MaxBytes gives the maximum size of the cache (the setting
	// mirror.max_size). The mirror calls it each time it uses the value.
	// Zero or less turns the cache off: the mirror then keeps nothing and
	// gets each request from the registry. Nil means DefaultMaxBytes.
	MaxBytes func() int64
	// HostCredentials tells if the mirror can use the registry credentials
	// of the host user (the setting mirror.host_credentials). The mirror
	// calls it for each new connection to a registry. Nil means yes.
	HostCredentials func() bool
	// Keychain gives the registry credentials of the host user. Nil means
	// authn.DefaultKeychain (the Docker configuration and the credential
	// helpers of the host user).
	Keychain authn.Keychain
	// Upstreams gives the registries that replace others (the setting
	// mirror.upstreams). The mirror calls it for each request, and sends
	// the request of a guest for docker.io, for example, to the registry of
	// the company. The policy of the sandbox must allow that registry. Nil
	// means none.
	Upstreams func() registrymap.Map
	// Local gives the images of the host to the builder sandboxes
	// (BuilderHandler). Nil means no images.
	Local LocalImages
	// Logger receives the log records of the mirror. Nil means no log.
	Logger *slog.Logger

	// hooks changes the clock and the disk checks in tests.
	hooks *testHooks
}

// testHooks changes the clock and the disk checks of a Mirror in tests.
type testHooks struct {
	now       func() time.Time
	freeBytes func(dir string) (int64, error)
	minFree   int64
}

// Mirror is the cache of the registry mirror. One Mirror serves all
// sandboxes. Its methods are safe for concurrent use.
type Mirror struct {
	opts    Options
	log     *slog.Logger
	kc      authn.Keychain
	dir     string
	blobDir string
	metaDir string
	tmpDir  string

	// now, freeBytes, minFree and idle are fields so that tests can
	// change them.
	now       func() time.Time
	freeBytes func(dir string) (int64, error)
	minFree   int64
	// idle is the time that one read of an upstream body can wait for
	// data.
	idle time.Duration

	mu sync.Mutex
	// entries holds the cache entries by the hex part of their digest.
	entries map[string]*entry
	// usage is the sum of the sizes of the entries.
	usage int64
	// reserved is the size of the cache writes that run now.
	reserved int64
	// gen changes on each Clear. A cache write that started before a
	// Clear does not add its entry.
	gen uint64
	// sandboxes holds the state that the handlers of one sandbox share.
	sandboxes map[string]*sandboxState

	closeOnce sync.Once
	closed    chan struct{}
	wg        sync.WaitGroup
}

// Access tells what the mirror did for one request of a guest. The handler
// gives one Access to the rec function of Handler after each request. It
// never holds a header value, a credential, a token or a query string.
type Access struct {
	// Method is GET or HEAD, or the method that the mirror refused.
	Method string
	// Path is the path of the request, without the query. Control
	// characters are replaced and the length is limited.
	Path string
	// Registry is the host (and port) of the registry, for example
	// "index.docker.io". It is empty for /v2/ and for a refused request.
	Registry string
	// Repo is the repository, for example "library/alpine".
	Repo string
	// Kind is KindPing, KindManifest, KindBlob or KindOther.
	Kind string
	// Ref is the tag or the digest of the request.
	Ref string
	// Cached tells that the answer came from the cache or from the tag
	// cache in memory.
	Cached bool
	// Local tells that the answer came from Options.Local.
	Local bool
	// Status is the HTTP status of the answer.
	Status int
	// Bytes is the number of body bytes that the guest got.
	Bytes int64
	// Error is a short reason when the request failed, for example
	// "the registry answered 500". It never holds a value from a header.
	Error string
}

// DeniedError is the error that the upstream transport returns when the
// policy of the sandbox refuses a host. The mirror then answers 403 with
// the Distribution error code DENIED.
type DeniedError struct {
	// Host is the host that the policy refused.
	Host string
	// RuleID is the ID of the rule that refused the host.
	RuleID string
	// Reason is the reason of the policy decision.
	Reason string
}

func (e *DeniedError) Error() string {
	return fmt.Sprintf("blocked by Sandpit policy: %s (rule %s)", e.Host, e.RuleID)
}

// guestText is the text of the DENIED error that the guest sees.
func (e *DeniedError) guestText() string {
	return fmt.Sprintf("Blocked by Sandpit policy: %s (rule %s)", cleanText(e.Host, 253), cleanText(e.RuleID, 128))
}

// Open opens the cache in o.Dir. It makes the folders when they do not
// exist, removes the files that a stopped write left, and drops the entries
// whose files do not agree with their records. It starts an eviction pass
// at once and then each hour, until Close.
func Open(o Options) (*Mirror, error) {
	if o.Dir == "" {
		return nil, errors.New("mirror: no cache folder")
	}
	dir, err := filepath.Abs(o.Dir)
	if err != nil {
		return nil, fmt.Errorf("mirror: cache folder: %w", err)
	}
	m := &Mirror{
		opts:      o,
		log:       o.Logger,
		kc:        o.Keychain,
		dir:       dir,
		blobDir:   filepath.Join(dir, "blobs", "sha256"),
		metaDir:   filepath.Join(dir, "meta"),
		tmpDir:    filepath.Join(dir, "tmp"),
		now:       time.Now,
		freeBytes: diskspace.Free,
		minFree:   MinFreeBytes,
		idle:      bodyIdleTimeout,
		entries:   map[string]*entry{},
		sandboxes: map[string]*sandboxState{},
		closed:    make(chan struct{}),
	}
	if m.log == nil {
		m.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if m.kc == nil {
		m.kc = authn.DefaultKeychain
	}
	if hk := o.hooks; hk != nil {
		if hk.now != nil {
			m.now = hk.now
		}
		if hk.freeBytes != nil {
			m.freeBytes = hk.freeBytes
		}
		m.minFree = hk.minFree
	}
	for _, d := range []string{m.dir, m.blobDir, m.metaDir, m.tmpDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("mirror: make the cache folder: %w", err)
		}
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	m.wg.Add(1)
	go m.evictLoop()
	return m, nil
}

// Close stops the eviction loop. The cache stays on disk. Handlers still
// work after Close, but the hourly eviction pass stops.
func (m *Mirror) Close() error {
	m.closeOnce.Do(func() { close(m.closed) })
	m.wg.Wait()
	return nil
}

// Usage returns the size of the cache in bytes: the sum of the sizes of
// the manifests and the blobs that it keeps.
func (m *Mirror) Usage() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.usage
}

// Clear removes all entries of the cache and returns the number of bytes
// that it freed. It keeps an entry that a guest reads at this time. A
// download that runs at this time does not go into the cache.
func (m *Mirror) Clear() (int64, error) {
	m.mu.Lock()
	m.gen++
	m.mu.Unlock()
	return m.evict(0, true)
}

// maxBytes returns the maximum cache size. Zero or less means no cache.
func (m *Mirror) maxBytes() int64 {
	if m.opts.MaxBytes == nil {
		return DefaultMaxBytes
	}
	return m.opts.MaxBytes()
}

// hostCredentials tells if the mirror can use the credentials of the host
// user.
func (m *Mirror) hostCredentials() bool {
	return m.opts.HostCredentials == nil || m.opts.HostCredentials()
}

// cleanText makes text from another package or from a registry safe to
// show: it replaces control characters, bidi controls and bad UTF-8 with
// spaces. It cuts the text to at most max bytes and then adds "..." to show
// the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// errText returns a short, safe text for an error of the file system.
func errText(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return cleanText(pe.Op+": "+pe.Err.Error(), maxErrText)
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return cleanText(le.Op+": "+le.Err.Error(), maxErrText)
	}
	return cleanText(err.Error(), maxErrText)
}

// contextDone tells if err comes from a context that ended.
func contextDone(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// ensure Handler gives an http.Handler.
var _ http.Handler = (*handler)(nil)
