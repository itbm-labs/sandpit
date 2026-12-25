package services

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Limits of the template builds.
const (
	// MaxBuildLines is the number of output lines that the app keeps for
	// each build.
	MaxBuildLines = 10000
	// MaxBuilds is the most builds that run at the same time.
	MaxBuilds = 4
	// maxFinishedBuilds is the number of finished builds that the app
	// keeps.
	maxFinishedBuilds = 20
	// maxBuildArgs is the most build arguments of one build.
	maxBuildArgs = 64
	// maxBuildLine is the longest output line in bytes that the app keeps.
	maxBuildLine = 4096
	// buildFlush is how often the app sends new output lines.
	buildFlush = 200 * time.Millisecond
	// maxSaveExclude is the most paths that a template save leaves out,
	// as in the API.
	maxSaveExclude = 64
)

// buildArgKey is the form of the key of a build argument.
var buildArgKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// BuildRequest asks for a template build with the CLI.
type BuildRequest struct {
	// Context is the absolute path of the build folder. An official build
	// has no folder.
	Context string `json:"context"`
	// Dockerfile is the absolute path of the Dockerfile. Empty: the
	// Dockerfile in Context.
	Dockerfile string `json:"dockerfile"`
	// Tag is the name and tag of the new template, for example
	// my-template:1.
	Tag string `json:"tag"`
	// BuildArgs are build arguments as K=V.
	BuildArgs []string `json:"build_args"`
	// Official is the name of an official agent template to build, for
	// example claude-code.
	Official string `json:"official"`
}

// BuildEvent is the data of the event "sandpit:build": new output lines
// of a build, and its end. The lines come from the builder sandbox: show
// them only as text.
type BuildEvent struct {
	ID    string   `json:"id"`
	Lines []string `json:"lines,omitempty"`
	// First is the number of output lines of the build before Lines, so
	// the index of the first line of Lines. The first line of a BuildLog
	// has the index Dropped. With these indexes, a front end can join a
	// BuildLog and the events with no line twice and no line lost.
	First int `json:"first"`
	// Done tells that the build ended.
	Done bool `json:"done"`
	// ExitCode is the exit code of the CLI when Done is true. 0 tells
	// that the build worked.
	ExitCode int `json:"exit_code"`
	// Error tells why the build could not run or was cancelled.
	Error string `json:"error,omitempty"`
}

// BuildInfo tells the state of a build.
type BuildInfo struct {
	ID        string       `json:"id"`
	Request   BuildRequest `json:"request"`
	StartedAt time.Time    `json:"started_at"`
	Done      bool         `json:"done"`
	ExitCode  int          `json:"exit_code"`
	Error     string       `json:"error,omitempty"`
	Cancelled bool         `json:"cancelled"`
}

// BuildLog is the kept output of a build.
type BuildLog struct {
	Info  BuildInfo `json:"info"`
	Lines []string  `json:"lines"`
	// Dropped is the number of old lines that the app did not keep.
	Dropped int `json:"dropped"`
}

// TemplateService manages the templates.
type TemplateService struct {
	d      *Deps
	builds *builds
}

// List returns the templates.
func (s *TemplateService) List(ctx context.Context) ([]api.Template, error) {
	return s.d.Client.ListTemplates(ctx)
}

// Pull pulls a template. It returns the operation; give its ID to
// SandboxService.Wait.
func (s *TemplateService) Pull(ctx context.Context, ref string) (*api.Operation, error) {
	if ref == "" || len(ref) > 1024 || hasControl(ref) {
		return nil, invalidf("the template reference is not valid")
	}
	return s.d.Client.PullTemplate(ctx, ref)
}

// Remove removes a template.
func (s *TemplateService) Remove(ctx context.Context, id string) error {
	if err := checkID("template", id); err != nil {
		return err
	}
	return s.d.Client.DeleteTemplate(ctx, id)
}

// Save saves a sandbox as a new template. It returns the operation; give
// its ID to SandboxService.Wait, or to CancelSave to stop the save.
func (s *TemplateService) Save(ctx context.Context, req api.TemplateSave) (*api.Operation, error) {
	if err := checkSave(req); err != nil {
		return nil, err
	}
	return s.d.Client.SaveTemplate(ctx, req)
}

// CancelSave cancels a template save that did not end. It refuses an
// operation of another kind. The operation then fails with the code
// conflict.
func (s *TemplateService) CancelSave(ctx context.Context, opID string) (*api.Operation, error) {
	if err := checkID("operation", opID); err != nil {
		return nil, err
	}
	op, err := s.d.Client.GetOperation(ctx, opID)
	if err != nil {
		return nil, err
	}
	if op.Kind != api.OperationKindTemplateSave {
		return nil, errorf(CodeConflict, "the operation %s is not a template save", quoteText(opID))
	}
	return s.d.Client.CancelOperation(ctx, opID)
}

// checkSave checks a template save request before the app sends it. The
// daemon checks it again.
func checkSave(req api.TemplateSave) error {
	if err := checkID("sandbox", req.Sandbox); err != nil {
		return err
	}
	if req.Ref == "" || len(req.Ref) > 1024 || hasControl(req.Ref) || strings.HasPrefix(req.Ref, "-") {
		return invalidf("the template reference is not valid")
	}
	if _, err := imageref.Normalise(req.Ref); err != nil {
		return invalidf("the template reference is not valid: %v", err)
	}
	if req.Exclude != nil {
		if len(*req.Exclude) > maxSaveExclude {
			return invalidf("at most %d paths to leave out", maxSaveExclude)
		}
		for _, p := range *req.Exclude {
			if p == "" || len(p) > 4096 || hasControl(p) {
				return invalidf("a path to leave out is not valid")
			}
		}
	}
	return nil
}

// Build starts a template build with the CLI ("sandpit template build").
// It returns the ID of the build. The output comes as "sandpit:build"
// events.
func (s *TemplateService) Build(_ context.Context, req BuildRequest) (string, error) {
	return s.builds.start(req)
}

// CancelBuild stops a build. The CLI then removes its builder sandbox.
func (s *TemplateService) CancelBuild(_ context.Context, id string) error {
	return s.builds.cancel(id)
}

// Builds returns the running builds and the last finished builds.
func (s *TemplateService) Builds(context.Context) []BuildInfo {
	return s.builds.list()
}

// BuildLog returns the kept output of a build: at most the last 10 000
// lines.
func (s *TemplateService) BuildLog(_ context.Context, id string) (*BuildLog, error) {
	return s.builds.log(id)
}

// ServiceShutdown stops the running builds when the app stops. Wails calls
// it; it is not a bound method.
func (s *TemplateService) ServiceShutdown() error {
	s.builds.stopAll()
	return nil
}

// builds runs the template builds, or the kit builds of the KitService.
type builds struct {
	cli  CLI
	emit Emitter
	host string
	stat func(string) (os.FileInfo, error)
	// event is the name of the Wails event of the output: EventBuild or
	// EventKitBuild.
	event string
	// prefix starts the ID of each build, for example "build-".
	prefix string

	mu  sync.Mutex
	m   map[string]*build
	seq int
}

type build struct {
	info    BuildInfo
	lines   []string
	dropped int
	pending []string
	// total is the number of output lines of the build. pendingFirst is
	// the index of the first line of pending.
	total        int
	pendingFirst int
	proc         Process
	// step and steps are the last step of the Dockerfile that the output
	// names, or 0 (parseBuildStep).
	step, steps int
}

// buildStatus is a summary of a build for a job (job.go).
type buildStatus struct {
	info BuildInfo
	// last is the last output line that is not empty.
	last        string
	step, steps int
}

// status returns the summary of a build.
func (b *builds) status(id string) (buildStatus, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	x, ok := b.m[id]
	if !ok {
		return buildStatus{}, errorf(CodeNotFound, "no build %s", quoteText(id))
	}
	st := buildStatus{info: x.info, step: x.step, steps: x.steps}
	for i := len(x.lines) - 1; i >= 0 && i >= len(x.lines)-20; i-- {
		if x.lines[i] != "" {
			st.last = x.lines[i]
			break
		}
	}
	return st, nil
}

func newBuilds(cli CLI, emit Emitter, host string) *builds {
	return newBuildsFor(cli, emit, host, EventBuild, "build-")
}

// newBuildsFor returns a runner of builds that sends its output as the
// event of the name event. The ID of each build starts with prefix.
func newBuildsFor(cli CLI, emit Emitter, host, event, prefix string) *builds {
	return &builds{cli: cli, emit: emit, host: host, stat: os.Stat, event: event, prefix: prefix, m: map[string]*build{}}
}

// buildArgs checks a request and returns the arguments of the CLI. Each
// option has the form --name=value, so that no value can be read as
// another option, and the build folder comes after "--".
func (b *builds) buildArgs(req BuildRequest) ([]string, error) {
	args := []string{"--no-input", "template", "build"}
	if req.Official != "" {
		if _, ok := officialtemplates.Lookup(req.Official); !ok {
			return nil, invalidf("unknown official template %s", quoteText(req.Official))
		}
		if req.Context != "" || req.Dockerfile != "" {
			return nil, invalidf("an official build has no build folder and no Dockerfile")
		}
		args = append(args, "--official="+req.Official)
	}
	if req.Tag != "" {
		if hasControl(req.Tag) || strings.HasPrefix(req.Tag, "-") {
			return nil, invalidf("the tag is not a valid template name")
		}
		if _, err := imageref.Normalise(req.Tag); err != nil {
			return nil, invalidf("the tag is not a valid template name: %v", err)
		}
		args = append(args, "--tag="+req.Tag)
	}
	if req.Dockerfile != "" {
		if err := b.checkPath("Dockerfile", req.Dockerfile, false); err != nil {
			return nil, err
		}
		args = append(args, "--file="+req.Dockerfile)
	}
	if len(req.BuildArgs) > maxBuildArgs {
		return nil, invalidf("at most %d build arguments", maxBuildArgs)
	}
	for _, a := range req.BuildArgs {
		k, v, ok := strings.Cut(a, "=")
		if !ok || !buildArgKey.MatchString(k) {
			return nil, invalidf("a build argument must have the form KEY=VALUE")
		}
		if hasControl(v) || len(v) > 4096 {
			return nil, invalidf("the value of the build argument %s is not valid", k)
		}
		args = append(args, "--build-arg="+a)
	}
	if req.Official == "" {
		if req.Context == "" {
			return nil, invalidf("select a build folder")
		}
		if err := b.checkPath("build folder", req.Context, true); err != nil {
			return nil, err
		}
		args = append(args, "--", req.Context)
	}
	return args, nil
}

// checkPath checks an absolute, clean path of a folder (dir) or of a
// regular file that exists.
func (b *builds) checkPath(what, p string, dir bool) error {
	if hasControl(p) || !isAbsClean(p) {
		return invalidf("the %s must be an absolute, clean path", what)
	}
	fi, err := b.stat(p)
	switch {
	case err != nil:
		return invalidf("the %s %s does not exist", what, quoteText(p))
	case dir && !fi.IsDir():
		return invalidf("the %s %s is not a folder", what, quoteText(p))
	case !dir && !fi.Mode().IsRegular():
		return invalidf("the %s %s is not a file", what, quoteText(p))
	}
	return nil
}

func (b *builds) start(req BuildRequest) (string, error) {
	args, err := b.buildArgs(req)
	if err != nil {
		return "", err
	}
	return b.run(req, args)
}

// run starts the CLI with args, which the caller checked. req is the
// request that BuildInfo shows.
func (b *builds) run(req BuildRequest, args []string) (string, error) {
	b.mu.Lock()
	running := 0
	for _, x := range b.m {
		if !x.info.Done {
			running++
		}
	}
	if running >= MaxBuilds {
		b.mu.Unlock()
		return "", errorf(CodeConflict, "%d builds run already; wait for a build to end", MaxBuilds)
	}
	b.seq++
	id := b.prefix + strconv.Itoa(b.seq)
	x := &build{info: BuildInfo{ID: id, Request: req, StartedAt: time.Now()}}
	b.m[id] = x
	b.mu.Unlock()

	proc, err := b.cli.Start(args, func(line string) { b.addLine(x, line) })
	if err != nil {
		b.finish(x, -1, AsError(err).Message)
		return "", err
	}
	b.mu.Lock()
	x.proc = proc
	cancelled := x.info.Cancelled
	b.mu.Unlock()
	if cancelled {
		// CancelBuild came before the process was known.
		_ = proc.Interrupt()
	}

	stop := make(chan struct{})
	flushed := make(chan struct{})
	go b.flushLoop(x, stop, flushed)
	go func() {
		code, werr := proc.Wait()
		close(stop)
		// The last event must come after all other events of the build.
		<-flushed
		msg := ""
		if werr != nil {
			msg = cleanText(werr.Error(), 500)
		}
		b.finish(x, code, msg)
	}()
	return id, nil
}

// addLine keeps one output line of a build.
func (b *builds) addLine(x *build, line string) {
	line = cleanLine(line)
	b.mu.Lock()
	defer b.mu.Unlock()
	// The stages of a build can have the same or different step counts, and
	// their steps can run at the same time. Do not go back in one stage.
	if step, steps, ok := parseBuildStep(line); ok && (steps != x.steps || step > x.step) {
		x.step, x.steps = step, steps
	}
	x.lines = append(x.lines, line)
	// Keep up to twice MaxBuildLines, so that the copy of the last
	// MaxBuildLines lines does not occur for each new line. log returns
	// only the last MaxBuildLines lines.
	if len(x.lines) >= 2*MaxBuildLines {
		over := len(x.lines) - MaxBuildLines
		x.lines = append([]string(nil), x.lines[over:]...)
		x.dropped += over
	}
	if len(x.pending) == 0 {
		x.pendingFirst = x.total
	}
	x.total++
	x.pending = append(x.pending, line)
	if over := len(x.pending) - MaxBuildLines; over > 0 {
		x.pending = x.pending[over:]
		x.pendingFirst += over
	}
}

// flushLoop sends the new lines of a build until stop closes. It closes
// flushed when it returns.
func (b *builds) flushLoop(x *build, stop, flushed chan struct{}) {
	defer close(flushed)
	t := time.NewTicker(buildFlush)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			b.mu.Lock()
			lines, first := x.pending, x.pendingFirst
			x.pending = nil
			b.mu.Unlock()
			if len(lines) > 0 {
				b.emit.Emit(b.event, BuildEvent{ID: x.info.ID, Lines: lines, First: first})
			}
		}
	}
}

// finish marks a build as done and sends the last lines with the end.
func (b *builds) finish(x *build, code int, msg string) {
	b.mu.Lock()
	x.info.Done = true
	x.info.ExitCode = code
	if x.info.Cancelled && msg == "" {
		msg = "the build was cancelled"
	}
	x.info.Error = msg
	lines, first := x.pending, x.pendingFirst
	if len(lines) == 0 {
		first = x.total
	}
	x.pending = nil
	b.prune()
	b.mu.Unlock()
	b.emit.Emit(b.event, BuildEvent{ID: x.info.ID, Lines: lines, First: first, Done: true, ExitCode: code, Error: msg})
}

// prune removes the oldest finished builds over maxFinishedBuilds. The
// caller holds b.mu.
func (b *builds) prune() {
	var done []*build
	for _, x := range b.m {
		if x.info.Done {
			done = append(done, x)
		}
	}
	if len(done) <= maxFinishedBuilds {
		return
	}
	sort.Slice(done, func(i, j int) bool { return done[i].info.StartedAt.Before(done[j].info.StartedAt) })
	for _, x := range done[:len(done)-maxFinishedBuilds] {
		delete(b.m, x.info.ID)
	}
}

func (b *builds) cancel(id string) error {
	b.mu.Lock()
	x, ok := b.m[id]
	if !ok {
		b.mu.Unlock()
		return errorf(CodeNotFound, "no build %s", quoteText(id))
	}
	if x.info.Done {
		b.mu.Unlock()
		return nil
	}
	x.info.Cancelled = true
	proc := x.proc
	b.mu.Unlock()
	if proc == nil {
		// start interrupts the process when it is known.
		return nil
	}
	if err := proc.Interrupt(); err != nil {
		return errorf(CodeInternal, "stop the build: %v", err)
	}
	return nil
}

func (b *builds) list() []BuildInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]BuildInfo, 0, len(b.m))
	for _, x := range b.m {
		out = append(out, x.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out
}

func (b *builds) log(id string) (*BuildLog, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	x, ok := b.m[id]
	if !ok {
		return nil, errorf(CodeNotFound, "no build %s", quoteText(id))
	}
	lines, dropped := x.lines, x.dropped
	if over := len(lines) - MaxBuildLines; over > 0 {
		lines, dropped = lines[over:], dropped+over
	}
	return &BuildLog{Info: x.info, Lines: append([]string(nil), lines...), Dropped: dropped}, nil
}

func (b *builds) stopAll() {
	b.mu.Lock()
	var procs []Process
	for _, x := range b.m {
		if !x.info.Done && x.proc != nil {
			x.info.Cancelled = true
			procs = append(procs, x.proc)
		}
	}
	b.mu.Unlock()
	for _, p := range procs {
		_ = p.Interrupt()
	}
}

// cleanLine makes an output line of a build safe to show: it keeps the
// text after the last carriage return (progress lines), removes ANSI
// escape sequences and replaces other control characters. It cuts the
// line to maxBuildLine bytes.
func cleanLine(s string) string {
	if i := strings.LastIndexByte(strings.TrimRight(s, "\r"), '\r'); i >= 0 {
		s = s[i+1:]
	}
	s = ansiEscape.ReplaceAllString(s, "")
	return cleanText(s, maxBuildLine)
}

// ansiEscape matches the ANSI escape sequences of terminals: CSI
// sequences, OSC sequences and two-byte escapes.
var ansiEscape = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|[@-Z\\\\-_])")

// isAbsClean tells if p is an absolute, clean path of this system.
func isAbsClean(p string) bool {
	return p != "" && len(p) <= 4096 && filepath.IsAbs(p) && filepath.Clean(p) == p
}
