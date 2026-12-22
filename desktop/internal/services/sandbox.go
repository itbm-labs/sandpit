package services

import (
	"context"
	"io"
	"runtime"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

// MaxPatch is the largest patch in bytes that SandboxService.Patch reads.
const MaxPatch = 8 << 20

// maxDiffPaths is the most paths of a Diff or Patch call.
const maxDiffPaths = 4096

// maxSeenItems is the largest number of expect items of PatchSeen: the
// limit of the daemon (review.MaxApplyPaths).
const maxSeenItems = 100000

// SandboxRow is one row of the Sandboxes screen.
type SandboxRow struct {
	// Sandbox is the sandbox as the daemon reports it.
	Sandbox api.Sandbox `json:"sandbox"`
	// CPUPercent is the CPU use of a running sandbox since the last List,
	// in percent of its CPU limit (of all host CPUs when it has no limit).
	// It is not set at the first List, and when the daemon cannot measure
	// the CPU time.
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
}

// PatchText is a unified diff of the changes of a review sandbox. The
// text comes from the guest: show it only as text.
type PatchText struct {
	Text string `json:"text"`
	// Truncated tells that the patch has more than 8 MiB, and that Text
	// has only the start.
	Truncated bool `json:"truncated"`
}

// SandboxService manages the sandboxes.
type SandboxService struct {
	d   *Deps
	cpu *cpuSamples
}

// List returns all sandboxes with their CPU and memory use.
func (s *SandboxService) List(ctx context.Context) ([]SandboxRow, error) {
	list, err := s.d.Client.ListSandboxes(ctx, &api.ListSandboxesParams{Usage: ptr(true)})
	if err != nil {
		return nil, err
	}
	return s.cpu.rows(list), nil
}

// Get returns one sandbox.
func (s *SandboxService) Get(ctx context.Context, id string) (*api.Sandbox, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.GetSandbox(ctx, id)
}

// Create creates a sandbox. It returns the operation; give its ID to Wait.
func (s *SandboxService) Create(ctx context.Context, req api.SandboxCreate) (*api.Operation, error) {
	return s.d.Client.CreateSandbox(ctx, req)
}

// Start starts a sandbox.
func (s *SandboxService) Start(ctx context.Context, id string) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.StartSandbox(ctx, id)
}

// Stop stops a sandbox.
func (s *SandboxService) Stop(ctx context.Context, id string) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.StopSandbox(ctx, id, nil)
}

// Remove removes a sandbox. With force, it also removes a running
// sandbox.
func (s *SandboxService) Remove(ctx context.Context, id string, force bool) (*api.Operation, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.RemoveSandbox(ctx, id, force)
}

// Wait waits for the end of an operation and returns it. A failed
// operation also gives its error.
func (s *SandboxService) Wait(ctx context.Context, opID string) (*api.Operation, error) {
	if err := checkID("operation", opID); err != nil {
		return nil, err
	}
	return s.d.Client.Wait(ctx, opID)
}

// OpenFolder opens the host folder of a sandbox in the file manager. The
// folder is the one that the daemon reports for the sandbox: its workspace,
// or the source repository of a clone. The front end gives only the
// sandbox ID, never a path.
func (s *SandboxService) OpenFolder(ctx context.Context, id string) error {
	dir, err := s.hostFolder(ctx, id)
	if err != nil {
		return err
	}
	return s.d.Opener.Folder(ctx, dir)
}

// OpenInEditor opens the host folder of a sandbox (see OpenFolder) in the
// editor of the preferences.
func (s *SandboxService) OpenInEditor(ctx context.Context, id string) error {
	dir, err := s.hostFolder(ctx, id)
	if err != nil {
		return err
	}
	p, err := s.d.Prefs.Load()
	if err != nil {
		return invalidf("%v", err)
	}
	return s.d.Opener.Editor(ctx, p.Editor, dir)
}

// hostFolder returns the host folder that the daemon reports for a
// sandbox: the workspace, or the source of a clone. The folder must be an
// absolute, clean path of a folder that exists.
func (s *SandboxService) hostFolder(ctx context.Context, id string) (string, error) {
	if err := checkID("sandbox", id); err != nil {
		return "", err
	}
	sb, err := s.d.Client.GetSandbox(ctx, id)
	if err != nil {
		return "", err
	}
	var cands []string
	if sb.Workspace != nil && *sb.Workspace != "" {
		cands = append(cands, *sb.Workspace)
	}
	if sb.Clone != nil && sb.Clone.Source != "" {
		cands = append(cands, sb.Clone.Source)
	}
	if len(cands) == 0 {
		return "", invalidf("the sandbox %s has no host folder", quoteText(sb.Name))
	}
	var lastErr error
	for _, c := range cands {
		if err := s.d.Opener.CheckFolder(c); err != nil {
			lastErr = err
			continue
		}
		return c, nil
	}
	return "", invalidf("%v", lastErr)
}

// Ports returns the published ports of a sandbox.
func (s *SandboxService) Ports(ctx context.Context, id string) ([]api.Port, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.ListPorts(ctx, id)
}

// PublishPort publishes a port of a sandbox on the host.
func (s *SandboxService) PublishPort(ctx context.Context, id string, p api.Port) (*api.Port, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.PublishPort(ctx, id, p)
}

// UnpublishPort removes a published port. hostIP selects the address when
// the port is published on more than one address; it can be empty.
func (s *SandboxService) UnpublishPort(ctx context.Context, id, hostIP string, hostPort int) error {
	if err := checkID("sandbox", id); err != nil {
		return err
	}
	if hostPort < 1 || hostPort > 65535 {
		return invalidf("the host port must be from 1 to 65535")
	}
	if hostIP == "" {
		return s.d.Client.UnpublishPort(ctx, id, hostPort)
	}
	return s.d.Client.UnpublishPortAddr(ctx, id, hostIP, hostPort)
}

// Diff returns the changes of a sandbox in review mode. paths selects
// changes; empty selects all. With stat, the daemon counts the added and
// deleted lines.
func (s *SandboxService) Diff(ctx context.Context, id string, paths []string, stat bool) (*api.ReviewDiff, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	if len(paths) > maxDiffPaths {
		return nil, invalidf("at most %d paths", maxDiffPaths)
	}
	return s.d.Client.SandboxDiff(ctx, id, &client.DiffOptions{Paths: paths, Stat: stat})
}

// Patch returns the unified diff of the changes of a sandbox in review
// mode. contextLines is the number of context lines, from 0 to 100; a
// negative number gives the default of the daemon. The patch is at most
// 8 MiB.
func (s *SandboxService) Patch(ctx context.Context, id string, paths []string, contextLines int) (*PatchText, error) {
	return s.patch(ctx, id, paths, nil, contextLines)
}

// PatchSeen is Patch for the changes that the app showed. expect holds
// their digests, from Diff: the daemon refuses the patch when the changes
// are not these changes any more (CodeConflict). Send the same digests in
// the expect list of Apply, so that the apply writes only the content
// that the patch showed.
func (s *SandboxService) PatchSeen(ctx context.Context, id string, paths []string, expect []api.ReviewExpect, contextLines int) (*PatchText, error) {
	if len(expect) > maxSeenItems {
		return nil, invalidf("at most %d expect items", maxSeenItems)
	}
	return s.patch(ctx, id, paths, expect, contextLines)
}

// patch is Patch with the expect items.
func (s *SandboxService) patch(ctx context.Context, id string, paths []string, expect []api.ReviewExpect, contextLines int) (*PatchText, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	if len(paths) > maxDiffPaths {
		return nil, invalidf("at most %d paths", maxDiffPaths)
	}
	opts := &client.PatchOptions{Paths: paths, Expect: expect}
	if contextLines > 100 {
		return nil, invalidf("the number of context lines must be from 0 to 100")
	}
	if contextLines >= 0 {
		opts.Context = &contextLines
	}
	rc, err := s.d.Client.SandboxPatch(ctx, id, opts)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, MaxPatch+1))
	if err != nil {
		return nil, errorf(CodeUnavailable, "read the patch: %v", err)
	}
	p := &PatchText{}
	if len(data) > MaxPatch {
		data = data[:MaxPatch]
		p.Truncated = true
	}
	p.Text = toValidUTF8(data)
	return p, nil
}

// Apply applies or discards changes of a sandbox in review mode.
func (s *SandboxService) Apply(ctx context.Context, id string, req api.ReviewApply) (*api.ReviewApplyResult, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	return s.d.Client.ApplySandboxChanges(ctx, id, req)
}

// toValidUTF8 returns the text with each bad byte replaced by U+FFFD.
// JSON would make the same change.
func toValidUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return string([]rune(string(b)))
}

// quoteText quotes a text from the daemon for a message.
func quoteText(s string) string { return "\"" + cleanText(s, 128) + "\"" }

// cpuSamples computes the CPU use of the sandboxes from two samples of
// their CPU time.
type cpuSamples struct {
	mu     sync.Mutex
	now    func() time.Time
	numCPU int
	last   map[string]cpuSample
}

type cpuSample struct {
	ns int64
	at time.Time
}

func newCPUSamples(now func() time.Time, numCPU int) *cpuSamples {
	if numCPU <= 0 {
		numCPU = runtime.NumCPU()
	}
	return &cpuSamples{now: now, numCPU: numCPU, last: map[string]cpuSample{}}
}

// rows makes the rows of a list and keeps the samples for the next call.
func (c *cpuSamples) rows(list []api.Sandbox) []SandboxRow {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	seen := make(map[string]bool, len(list))
	out := make([]SandboxRow, 0, len(list))
	for _, sb := range list {
		row := SandboxRow{Sandbox: sb}
		seen[sb.Id] = true
		if sb.CpuUsageNs == nil || sb.State != api.SandboxStateRunning {
			delete(c.last, sb.Id)
			out = append(out, row)
			continue
		}
		ns := *sb.CpuUsageNs
		if prev, ok := c.last[sb.Id]; ok && ns >= prev.ns && now.After(prev.at) {
			cpus := c.numCPU
			if sb.Resources.Cpus != nil && *sb.Resources.Cpus > 0 {
				cpus = *sb.Resources.Cpus
			}
			pct := float64(ns-prev.ns) / float64(now.Sub(prev.at).Nanoseconds()) * 100 / float64(cpus)
			pct = min(max(pct, 0), 100)
			row.CPUPercent = &pct
		}
		c.last[sb.Id] = cpuSample{ns: ns, at: now}
		out = append(out, row)
	}
	for id := range c.last {
		if !seen[id] {
			delete(c.last, id)
		}
	}
	return out
}
