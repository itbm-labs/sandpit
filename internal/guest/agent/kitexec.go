//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The hooks of a kit (lifecycle@1). A hook runs in the guest only, never
// on the host:
//
//   - The user comes from kitHookUser.
//   - The environment has only the baseline variables PATH, HOME and
//     HOSTNAME, and the variables of KitHook.Env. PATH comes from the
//     image (or a default), HOME from the user, and HOSTNAME from the
//     sandbox. In a sandbox with a display, DISPLAY is
//     guestproto.DisplayName. The shell of the hook adds PWD, OLDPWD,
//     SHLVL and "_".
//     Nothing comes from the environment of sandpit-init or of the host.
//   - The working folder is KitHook.Cwd, else the home folder of the user,
//     else "/".
//   - Standard input is /dev/null. Standard output and standard error go
//     to one pipe. The guest agent keeps the last MaxKitHookOutput bytes.
//   - The time limit is KitHook.TimeoutSec, else the default of the phase.
//     The step of the daemon also has a time limit (Request.TimeoutMS): a
//     hook stops before it, so that the answer gets to the daemon. At the
//     limit, the process group gets SIGTERM, and SIGKILL after
//     kitKillWait. The result then has the exit code kitTimeoutExit.
//
// The result of a hook goes to the daemon. The guest log gets only the
// phase, the number of the hook, its exit code and its duration: never its
// command, its environment or its output.

// Time limits of the hooks.
const (
	// kitInstallHookTimeout is the default limit of an install hook.
	kitInstallHookTimeout = 30 * time.Minute
	// kitStartupHookTimeout is the default limit of a startup hook.
	kitStartupHookTimeout = 10 * time.Minute
	// kitStepMargin is the time that the guest agent keeps for its answer
	// at the end of the time limit of the daemon step.
	kitStepMargin = 5 * time.Second
	// kitKillWait is the time from SIGTERM to SIGKILL at the time limit.
	kitKillWait = 5 * time.Second
)

// Exit codes of the hooks that did not end normally.
const (
	// kitTimeoutExit is the exit code of a hook that the time limit
	// stopped, as with timeout(1).
	kitTimeoutExit = 124
	// kitNoStartExit is the exit code of a hook that the guest agent
	// could not start, as with a shell for a command that it cannot find.
	kitNoStartExit = 127
)

// kitFrameReserve is the part of guestproto.MaxFrame that the parts of a
// kit answer other than the hook outputs can use.
const kitFrameReserve = 64 << 10

// kitHookBaseline are the baseline variables that the guest agent sets
// for a hook. A KitHook.Env item cannot replace them.
var kitHookBaseline = map[string]bool{
	"PATH": true, "HOME": true, "HOSTNAME": true, "TERM": true,
	"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true,
}

// tailBuffer keeps the last bytes that are written to it. It is safe for
// concurrent use.
type tailBuffer struct {
	mu    sync.Mutex
	max   int
	buf   []byte
	total int64
}

func newTailBuffer(max int) *tailBuffer { return &tailBuffer{max: max} }

// Write keeps the end of p and of the earlier data, at most max bytes.
func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.total += int64(len(p))
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return len(p), nil
	}
	if over := len(t.buf) + len(p) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	t.buf = append(t.buf, p...)
	return len(p), nil
}

// bytes returns a copy of the kept data.
func (t *tailBuffer) bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.buf)
}

// cleanHookOutput makes the output of a hook safe to show: valid UTF-8,
// with no control character other than newline and tab, at most max bytes.
// It keeps the end of the output. A byte sequence that is not valid UTF-8
// becomes U+FFFD. A carriage return becomes a newline when no newline
// follows it, else it goes. Other control characters become a space.
func cleanHookOutput(out []byte, max int) []byte {
	if max <= 0 {
		return nil
	}
	if len(out) > max {
		out = out[len(out)-max:]
		// Do not start in the middle of a character.
		for k := 1; k < utf8.UTFMax && len(out) > 0 && !utf8.RuneStart(out[0]); k++ {
			out = out[1:]
		}
	}
	b := make([]byte, 0, len(out))
	for len(out) > 0 {
		r, size := utf8.DecodeRune(out)
		switch {
		case r == utf8.RuneError && size <= 1:
			r = utf8.RuneError
		case r == '\r':
			if size < len(out) && out[size] == '\n' {
				out = out[size:]
				continue
			}
			r = '\n'
		case r == '\n' || r == '\t':
		case r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r == '\u2028' || r == '\u2029' || isBidiControl(r):
			r = ' '
		}
		b = utf8.AppendRune(b, r)
		out = out[size:]
	}
	// A replacement character takes three bytes, so the result can be
	// larger than the input. Keep the end again.
	for len(b) > max {
		_, size := utf8.DecodeRune(b)
		b = b[size:]
	}
	return b
}

// isBidiControl tells if r is a Unicode character that changes the text
// direction.
func isBidiControl(r rune) bool {
	switch {
	case r == '\u061c', r == '\u200e', r == '\u200f':
		return true
	case r >= '\u202a' && r <= '\u202e':
		return true
	case r >= '\u2066' && r <= '\u2069':
		return true
	}
	return false
}

// fitKitResults cuts the outputs of the results, so that a Response with
// them fits in one frame. The last results keep their output first: the
// last result is the hook that failed. Each output keeps its end. Each
// output is valid text from cleanHookOutput, and stays valid text.
func fitKitResults(results []guestproto.KitHookResult) []guestproto.KitHookResult {
	out := make([]guestproto.KitHookResult, len(results))
	copy(out, results)
	// Base64 makes 4 bytes of 3, and JSON adds the names and the codes.
	budget := (guestproto.MaxFrame - kitFrameReserve) / 4 * 3
	for i := len(out) - 1; i >= 0; i-- {
		o := out[i].Output
		if len(o) > guestproto.MaxKitHookOutput {
			o = cleanHookOutput(o, guestproto.MaxKitHookOutput)
		}
		if len(o) > budget {
			o = cleanHookOutput(o, budget)
		}
		budget -= len(o)
		if len(o) == 0 {
			o = nil
		}
		out[i].Output = o
	}
	// The budget has a large reserve, but a check costs little. Cut more
	// in the rare case that the answer is still too large.
	for range 8 {
		b, err := json.Marshal(guestproto.Response{OK: false, Error: strings.Repeat("x", 512), Kit: out})
		if err != nil || len(b) <= guestproto.MaxFrame {
			break
		}
		for i := range out {
			out[i].Output = cleanHookOutput(out[i].Output, len(out[i].Output)/2)
			if len(out[i].Output) == 0 {
				out[i].Output = nil
			}
		}
	}
	return out
}

// kitHookName returns the name of a hook result: the name of the hook,
// cut to valid text that CheckKitHookResults takes.
func kitHookName(h guestproto.KitHook) string {
	b := cleanHookOutput([]byte(h.Name), 400)
	return strings.ReplaceAll(strings.ReplaceAll(string(b), "\n", " "), "\t", " ")
}

// kitHookEnv returns the environment of a hook (see the comment at the
// top of the file). The result is sorted.
func (a *agent) kitHookEnv(h guestproto.KitHook, u userInfo) []string {
	m := map[string]string{
		"PATH": envValue(a.imageEnv, "PATH"),
		"HOME": u.Home,
	}
	if m["PATH"] == "" {
		m["PATH"] = defaultPath
	}
	host := a.cfg.Hostname
	if host == "" {
		host = a.cfg.Name
	}
	if host != "" {
		m["HOSTNAME"] = host
	}
	for _, kv := range h.Env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || kitHookBaseline[k] || strings.IndexByte(v, 0) >= 0 {
			continue
		}
		m[k] = v
	}
	kitOpenURLPath(a.cfg.Kit, m)
	kitClipboardPath(a.cfg.Kit, m)
	if a.cfg.Display != nil {
		// A hook of a sandbox with a display can open windows on it.
		m["DISPLAY"] = guestproto.DisplayName
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

// kitHookDir returns the working folder of a hook.
func kitHookDir(h guestproto.KitHook, u userInfo) (string, error) {
	if h.Cwd != "" {
		if fi, err := os.Stat(h.Cwd); err != nil || !fi.IsDir() {
			// The path can come from a kit argument: leave it out.
			return "", errors.New("the working folder of the hook does not exist")
		}
		return h.Cwd, nil
	}
	if strings.HasPrefix(u.Home, "/") {
		if fi, err := os.Stat(u.Home); err == nil && fi.IsDir() {
			return u.Home, nil
		}
	}
	return "/", nil
}

// kitHookLimit returns the time limit of a hook: its own limit or def,
// and not later than the deadline less kitStepMargin. A zero deadline
// sets no end.
func kitHookLimit(h guestproto.KitHook, def time.Duration, deadline time.Time, now time.Time) time.Duration {
	limit := def
	if h.TimeoutSec > 0 {
		limit = time.Duration(h.TimeoutSec) * time.Second
	}
	if !deadline.IsZero() {
		if left := deadline.Sub(now) - kitStepMargin; left < limit {
			limit = left
		}
	}
	return limit
}

// kitHookProc is a hook process that runs.
type kitHookProc struct {
	pid    int
	exited chan int
	read   chan struct{} // closed when the output pipe is read to the end
	out    *tailBuffer
	pipe   *os.File
	// drainTimeout limits the wait for the rest of the output (drain).
	drainTimeout time.Duration
}

// startKitHook starts the process of a hook. The guest agent keeps the
// last keep bytes of its output. The error text holds no argument and no
// environment value.
func (a *agent) startKitHook(h guestproto.KitHook, keep int) (*kitHookProc, error) {
	u, err := a.kitHookUser(h.User)
	if err != nil {
		return nil, fmt.Errorf("the user of the hook: %w", err)
	}
	env := a.kitHookEnv(h, u)
	dir, err := kitHookDir(h, u)
	if err != nil {
		return nil, err
	}
	path, err := lookPath(h.Argv[0], envValue(env, "PATH"), dir)
	if err != nil {
		return nil, errors.New("the command of the hook is not an executable file")
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		r.Close()
		w.Close()
		return nil, err
	}
	p := &kitHookProc{exited: make(chan int, 1), read: make(chan struct{}), out: newTailBuffer(keep), pipe: r, drainTimeout: a.drainTimeout()}
	attr := &syscall.ProcAttr{
		Dir:   dir,
		Env:   env,
		Files: []uintptr{null.Fd(), w.Fd(), w.Fd()},
		Sys:   &syscall.SysProcAttr{Setsid: true, Credential: credential(u)},
	}
	pid, err := a.forkExecKit(path, slices.Clone(h.Argv), attr, func(ws syscall.WaitStatus) {
		p.exited <- exitCode(ws)
	})
	w.Close()
	null.Close()
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("start the hook: %w", err)
	}
	p.pid = pid
	go func() {
		defer close(p.read)
		buf := make([]byte, 32<<10)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				_, _ = p.out.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	return p, nil
}

// wait waits for the hook until limit, and stops it at the limit. It
// returns the exit code and whether the limit stopped the hook.
func (p *kitHookProc) wait(r *reaper, limit time.Duration) (int, bool) {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case code := <-p.exited:
		p.drain()
		return code, false
	case <-timer.C:
	}
	_ = r.signalGroup(p.pid, syscall.SIGTERM)
	select {
	case <-p.exited:
	case <-time.After(kitKillWait):
		_ = r.signalGroup(p.pid, syscall.SIGKILL)
		<-p.exited
	}
	p.drain()
	return kitTimeoutExit, true
}

// drain waits a short time for the rest of the output, and then closes
// the pipe. A background process of the hook can keep the pipe open.
func (p *kitHookProc) drain() {
	select {
	case <-p.read:
	case <-time.After(p.drainTimeout):
	}
	_ = p.pipe.Close()
	<-p.read
}

// runKitHook runs one hook that is not a background hook, and returns its
// result.
func (a *agent) runKitHook(phase string, i int, h guestproto.KitHook, def time.Duration, deadline time.Time) guestproto.KitHookResult {
	res := guestproto.KitHookResult{Name: kitHookName(h)}
	limit := kitHookLimit(h, def, deadline, time.Now())
	if limit <= 0 {
		a.log.printf("kit %s hook %d: no time is left for the hook", phase, i)
		res.Exit = kitTimeoutExit
		res.Output = []byte("sandpit-init: no time is left for the hook\n")
		return res
	}
	start := time.Now()
	p, err := a.startKitHook(h, guestproto.MaxKitHookOutput)
	if err != nil {
		a.log.printf("kit %s hook %d: cannot start: %v", phase, i, err)
		res.Exit = kitNoStartExit
		res.Output = cleanHookOutput([]byte("sandpit-init: "+err.Error()+"\n"), guestproto.MaxKitHookOutput)
		return res
	}
	code, timedOut := p.wait(a.reaper, limit)
	out := p.out.bytes()
	if timedOut {
		out = append(out, fmt.Sprintf("\nsandpit-init: the hook did not end in %s\n", limit.Round(time.Second))...)
		a.log.printf("kit %s hook %d: stopped at the time limit of %s", phase, i, limit.Round(time.Second))
	}
	res.Exit = code
	res.Output = cleanHookOutput(out, guestproto.MaxKitHookOutput)
	a.log.printf("kit %s hook %d: exit code %d after %s", phase, i, code, time.Since(start).Round(time.Millisecond))
	return res
}

// startBackgroundHook starts a background startup hook and does not wait
// for it. The hook has no time limit unless KitHook.TimeoutSec sets one.
// Its output is read and dropped, so that it never blocks on a full pipe.
func (a *agent) startBackgroundHook(i int, h guestproto.KitHook) error {
	p, err := a.startKitHook(h, 0)
	if err != nil {
		return err
	}
	a.log.printf("kit startup hook %d: started in the background, pid %d", i, p.pid)
	go func() {
		defer recoverLog(a.log, "background hook")
		var code int
		if h.TimeoutSec > 0 {
			var timedOut bool
			code, timedOut = p.wait(a.reaper, time.Duration(h.TimeoutSec)*time.Second)
			if timedOut {
				a.log.printf("kit startup hook %d: stopped at its time limit", i)
			}
		} else {
			code = <-p.exited
			p.drain()
		}
		a.log.printf("kit startup hook %d (background): exit code %d", i, code)
	}()
	return nil
}

// kitLaunch returns the command of the workload for the agent session:
// Launch with the Interactive tail, because the agent session is a TTY
// session. With sbx@1, bash starts the command, so that bash reads the file
// of BASH_ENV first. It returns nil when the kits have no workload.
func kitLaunch(kc *guestproto.KitConfig) []string {
	if kc == nil || len(kc.Launch) == 0 {
		return nil
	}
	argv := append(slices.Clone(kc.Launch), kc.Interactive...)
	if kc.ImageUser {
		// bash -c with no terminal is not interactive, so it reads
		// BASH_ENV. Then exec gives the process to the workload.
		argv = append([]string{"/bin/bash", "-c", `exec "$@"`, "bash"}, argv...)
	}
	return argv
}

// sbxEnvNames are the variables of sbx@1 that only the runtime sets.
var sbxEnvNames = []string{"IS_SANDBOX", "SANDBOX_ID", "SANDBOX_NAME", "WORKSPACE_DIR"}

// kitExecEnv adds the runtime variables of the kits (KitConfig.RuntimeEnv)
// to the environment of an exec, after all other layers. With sbx@1, the
// runtime owns the sbx@1 variables: a value from another layer goes, also
// when RuntimeEnv does not set the variable (for example WORKSPACE_DIR
// with no workspace). Kit.Shell sets SHELL. The result is sorted.
func kitExecEnv(kc *guestproto.KitConfig, env []string) []string {
	if kc == nil {
		return env
	}
	m := make(map[string]string, len(env)+len(kc.RuntimeEnv))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	if kc.ImageUser {
		for _, k := range sbxEnvNames {
			delete(m, k)
		}
	}
	if kc.Shell != "" {
		m["SHELL"] = kc.Shell
	}
	for k, v := range kc.RuntimeEnv {
		m[k] = v
	}
	kitOpenURLPath(kc, m)
	kitClipboardPath(kc, m)
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}
