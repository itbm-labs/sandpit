package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/personal"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The personal setup of the user (config.Personal).
//
// The dotfiles, the packages and the shell are one layer on the base image of
// a template. The daemon makes the layer one time for each base image and each
// setup, and the next sandboxes start with it:
//
//  1. It makes a setup sandbox from the base image: a mountless sandbox with
//     the network policy and the credentials of a normal one. Its field Setup
//     tells what it is, so that the daemon removes it after a crash.
//  2. It copies the dotfiles into the setup sandbox and runs the steps of
//     package personal.
//  3. It saves the setup sandbox as an image, as a template save does. So the
//     scan for secrets also counts here.
//
// The files of an official agent template then go on top of that image, in the
// same way as on a base image of the user (baseimage.go). So a new version of
// an agent needs no new personal layer. For a template of the user, the
// personal layer is on top of the template.
//
// A setup that fails does not stop a create: the sandbox then has no personal
// layer, and a warning with the last lines of the output.
//
// The Git identity and the variables are not in the image. They apply at each
// start. Nothing of the personal setup goes into a sandbox with a workload
// kit, into a helper sandbox, into a builder sandbox, or into a sandbox with
// NoPersonal.

const (
	// LabelPersonal is the label of a setup sandbox.
	LabelPersonal = "io.sandpit.personal"
	// The labels of a personal image. They hold only hashes, because an image
	// can go to other people.
	labelPersonalKey    = "io.sandpit.personal.key"
	labelPersonalBase   = "io.sandpit.personal.base"
	labelPersonalSource = "io.sandpit.personal.source"
	labelPersonalCommit = "io.sandpit.personal.commit"

	// personalRepo starts the reference of each personal image. No registry
	// has this host.
	personalRepo = officialtemplates.Registry + "/personal/"
	// personalStep limits one step of the setup, and personalTail is the
	// number of bytes of its output that an error shows.
	personalStep = 15 * time.Minute
	personalTail = 600
)

// SetupInfo tells that a sandbox makes a personal image, and the agent user
// that the image is for.
type SetupInfo struct {
	User string `json:"user"`
	Home string `json:"home"`
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
}

func (s *SetupInfo) check() error {
	if s != nil && (s.User == "" || !isAbsClean(s.Home)) {
		return errors.New("the setup part of the sandbox is not valid")
	}
	return nil
}

// personalRequest selects the template of a create or a recreate as the user
// asked for it: the settings with the base image of the request, and its
// template.
type personalRequest struct {
	agent agents.Agent
	// def is the agent file of the agent, or nil.
	def      *agentdef.Definition
	settings config.Settings
	template string
	// pull is the pull policy of the request, for the image under the setup.
	pull PullPolicy
}

// personalFor returns the personal setup for the sandbox sb. It is the zero
// value when the sandbox does not get it.
func (m *manager) personalFor(sb *Sandbox) config.Personal {
	p := m.settings().Personal
	if sb.NoPersonal || sb.Helper != nil || sb.Builder != nil || sb.Setup != nil || hasWorkloadKit(sb) || !p.Active() {
		return config.Personal{}
	}
	return p
}

// gitIdentityFor returns the Git identity for the sandbox sb: the one of the
// personal setup, and the one of the host for what it does not have. A setup
// sandbox has none, so that the dotfiles can bring their own .gitconfig.
func (m *manager) gitIdentityFor(ctx context.Context, sb *Sandbox) (name, email string) {
	if sb.Setup != nil {
		return "", ""
	}
	if m.gitIdentity != nil {
		name, email = m.gitIdentity(ctx)
	}
	g := m.personalFor(sb).Git
	if g.Name != "" {
		name = g.Name
	}
	if g.Email != "" {
		email = g.Email
	}
	return name, email
}

// personalEnv adds the variables of the personal setup to the variables env of
// the agent. The variables that the user gave to the sandbox win later. With
// personal.git.sign and the SSH agent, Git signs with the first key of the
// agent: the variables GIT_CONFIG_* need no change of a file.
func (m *manager) personalEnv(sb *Sandbox, env map[string]string) map[string]string {
	p := m.personalFor(sb)
	sign := p.Git.Sign && sshForwarding(sb)
	if len(p.Env) == 0 && !sign {
		return env
	}
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, p.Env)
	if _, has := out["GIT_CONFIG_COUNT"]; sign && !has && sb.Env["GIT_CONFIG_COUNT"] == "" {
		conf := [][2]string{{"gpg.format", "ssh"}, {"gpg.ssh.defaultKeyCommand", "ssh-add -L"}, {"commit.gpgsign", "true"}, {"tag.gpgsign", "true"}}
		for i, kv := range conf {
			n := strconv.Itoa(i)
			out["GIT_CONFIG_KEY_"+n], out["GIT_CONFIG_VALUE_"+n] = kv[0], kv[1]
		}
		out["GIT_CONFIG_COUNT"] = strconv.Itoa(len(conf))
	}
	return out
}

// personalTemplate makes the personal image for the sandbox e when the store
// does not have it, and returns the settings and the template that give the
// template on that image. ok is false when the sandbox gets no personal image:
// the user has no setup, or the setup failed. An error is only the end of ctx
// or a remove of e.
func (m *manager) personalTemplate(ctx context.Context, e *entry, r *personalRequest, progress func(string)) (out *personalRequest, warnings []string, ok bool, err error) {
	sb, _ := m.snapshot(e)
	p := m.personalFor(sb)
	if r == nil || !p.HasImage() || m.tpl == nil {
		return nil, nil, false, nil
	}
	cctx, done, alive := m.stopOnRemove(ctx, e)
	if !alive {
		return nil, nil, false, newError(CodeUnavailable, "", "the personal setup did not start: %v", errPullRemoved)
	}
	out, warnings, err = m.personalOn(cctx, e, p, r, progress)
	removed := errors.Is(context.Cause(cctx), errPullRemoved)
	done()
	switch {
	case ctx.Err() != nil:
		return nil, nil, false, asError(ctx.Err(), CodeUnavailable)
	case removed:
		return nil, nil, false, newError(CodeUnavailable, "", "the personal setup stopped: %v", errPullRemoved)
	case err != nil:
		text := asError(err, CodeInternal).Message
		m.log.Warn("the personal setup failed", "sandbox", sb.Name, "err", text)
		w := "This sandbox does not have your personal setup: " + strings.TrimSuffix(text, ".") + ". Correct the key personal in settings.yaml, then make the sandbox again."
		progress(w)
		return nil, append(warnings, w), false, nil
	}
	return out, warnings, true, nil
}

// personalOn is personalTemplate for the setup p.
func (m *manager) personalOn(ctx context.Context, e *entry, p config.Personal, r *personalRequest, progress func(string)) (*personalRequest, []string, error) {
	sb, _ := m.snapshot(e)
	base, custom, xerr := m.personalBase(r, sb.Display)
	if xerr != nil {
		return nil, nil, xerr
	}
	if custom && r.pull != "" {
		// The pull policy is for the image of the user, and not for the
		// image with the setup.
		_, release, err := m.resolveTemplate(ctx, e, base, r.pull, progress)
		if err != nil {
			return nil, nil, err
		}
		release()
	}
	set, err := personal.Load(ctx, p, m.personalCommit)
	if err != nil {
		return nil, nil, err
	}
	ref, err := m.personalImage(ctx, sb, base, set, p.Env, progress)
	if err != nil {
		return nil, personalNotes(set), err
	}
	out := *r
	if custom {
		out.template = ref
		return &out, personalNotes(set), nil
	}
	if out.settings, xerr = m.withBaseImage(r.settings, r.agent.Name, r.def, ref, ""); xerr != nil {
		return nil, personalNotes(set), xerr
	}
	out.template = ""
	return &out, personalNotes(set), nil
}

// personalNotes returns the notes of the setup as warnings. A file name and an
// error of git can have control characters.
func personalNotes(set *personal.Setup) []string {
	var out []string
	for _, n := range set.Notes() {
		out = append(out, cleanText(n, maxErrText))
	}
	return out
}

// personalBase returns the image under the personal layer: the template of the
// user (custom), or the base image of the official template of the agent.
func (m *manager) personalBase(r *personalRequest, disp display.Size) (base string, custom bool, xerr *Error) {
	want := ""
	ref := r.template
	owner := templateOwner(r.agent.Name, r.def, r.settings)
	if b, ok := officialtemplates.LookupBase(ref); ok {
		ref, want = "", b.Name
	} else if ref == "" && r.def != nil && r.def.Image != "" {
		ref = r.def.Image
	} else if ref == "" {
		ref = r.settings.AgentTemplate(owner)
	}
	if ref == "" {
		base, xerr = selectBase(r.settings, owner, want, disp)
		return base, false, xerr
	}
	n, err := templates.NormaliseRef(ref)
	if err != nil {
		return "", false, errInvalid("", "bad template reference %q", cleanText(ref, 256))
	}
	return n, true, nil
}

// personalImages returns the personal images of the store, the newest first.
func (m *manager) personalImages() []*templates.Template {
	list := slices.DeleteFunc(m.tpl.List(), func(t *templates.Template) bool { return !strings.HasPrefix(t.Ref, personalRepo) })
	slices.SortStableFunc(list, func(a, b *templates.Template) int { return b.PulledAt.Compare(a.PulledAt) })
	return list
}

// personalCommit returns the commit of the dotfiles source in the newest
// personal image, or "" (personal.Known).
func (m *manager) personalCommit(source string) string {
	for _, t := range m.personalImages() {
		if l := t.Config.Labels; l[labelPersonalSource] == source {
			return l[labelPersonalCommit]
		}
	}
	return ""
}

// storedPersonal returns the reference of the personal image with the key key,
// or "". An image on an older version of the base image does not count, and
// also not one on a base image that the signature rules do not allow now.
func (m *manager) storedPersonal(base, key string) string {
	b, err := m.tpl.Get(base)
	if err != nil && len(m.signatureNeeds(base)) > 0 || err == nil && m.checkSigned(base, b, "") != nil {
		return ""
	}
	for _, t := range m.personalImages() {
		l := t.Config.Labels
		if l[labelPersonalKey] == key && (err != nil || l[templates.LabelBaseDigest] == b.Digest) {
			return t.Ref
		}
	}
	return ""
}

// personalImage returns the reference of the image with the setup set on the
// image base, and makes the image when the store does not have it.
func (m *manager) personalImage(ctx context.Context, sb *Sandbox, base string, set *personal.Setup, env map[string]string, progress func(string)) (string, error) {
	user, home, uid, gid := m.agentIdentity(sb)
	key := set.Key(base+"\x00"+basePin(base)+"\x00"+envKey(env), user, home)
	unlock, err := m.lockHelperKey(ctx, "personal/"+key)
	if err != nil {
		return "", asError(err, CodeUnavailable)
	}
	defer unlock()
	if ref := m.storedPersonal(base, key); ref != "" {
		return ref, nil
	}
	if _, xerr := m.saveExporter(sb); xerr != nil {
		return "", xerr
	}
	progress("making your personal setup; the next sandboxes use it again")
	name := "personal-setup-" + key[:8]
	if xerr := m.removeSetup(ctx, name); xerr != nil {
		return "", xerr
	}
	sum := sha256.Sum256([]byte(base + "\x00" + user))
	labels := map[string]string{labelPersonalKey: key, labelPersonalBase: hex.EncodeToString(sum[:8])}
	if set.Commit != "" {
		labels[labelPersonalSource], labels[labelPersonalCommit] = set.Source, set.Commit
	}
	// The sandbox goes also after a cancel.
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if xerr := m.removeSetup(rctx, name); xerr != nil {
			m.log.Warn("cannot remove the sandbox of the personal setup", "sandbox", name, "err", xerr.Message)
		}
	}()
	op, err := m.create(WithoutAgent(ctx), CreateRequest{
		Agent: helperAgent, Name: name, Mode: ModeMountless, Template: base, Backend: sb.Backend, Start: true, NoMCP: true,
		Labels: map[string]string{LabelPersonal: "setup"},
		setup:  &SetupInfo{User: user, Home: home, UID: uid, GID: gid},
	})
	if err != nil {
		return "", err
	}
	if err := m.waitOp(ctx, op.ID); err != nil {
		return "", err
	}
	if err := m.runPersonal(ctx, name, home, user, set, env, progress); err != nil {
		return "", err
	}
	t, err := m.savePersonal(ctx, name, base, key, labels, progress)
	if err != nil {
		return "", err
	}
	m.dropPersonal(t, labels[labelPersonalBase])
	return t.Ref, nil
}

// envKey returns the variables as a text for a key.
func envKey(env map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		fmt.Fprintf(&b, "%s=%q\n", k, env[k])
	}
	return b.String()
}

// removeSetup removes the setup sandbox name, when it exists.
func (m *manager) removeSetup(ctx context.Context, name string) *Error {
	e, xerr := m.lookup(name)
	if xerr != nil {
		return nil
	}
	if sb, _ := m.snapshot(e); sb.Setup == nil {
		return newError(CodeConflict, "Rename or remove the sandbox: sandpit rm "+name, "the personal setup needs the name %s, and another sandbox has it", name)
	}
	op, err := m.remove(ctx, name, true)
	if err == nil {
		err = m.waitOp(ctx, op.ID)
	}
	if xerr := asError(err, CodeInternal); err != nil && xerr.Code != CodeNotFound {
		return xerr
	}
	return nil
}

// runPersonal runs the steps of the setup in the setup sandbox name.
func (m *manager) runPersonal(ctx context.Context, name, home, user string, set *personal.Setup, env map[string]string, progress func(string)) error {
	sent := false
	for _, st := range set.Steps(user, home) {
		if st.Dotfiles && !sent {
			tmp, err := os.MkdirTemp("", "sandpit-personal-")
			if err != nil {
				return err
			}
			tree, err := set.Files(ctx, tmp)
			_ = os.RemoveAll(tmp)
			if err != nil {
				return err
			}
			if err := m.copyTo(ctx, name, home, bytes.NewReader(tree)); err != nil {
				return err
			}
			sent = true
		}
		progress(st.Title)
		req := ExecRequest{Cmd: st.Argv, Env: env, Workdir: home}
		if st.Root {
			req.User = "root"
		}
		out, code, err := m.runCommand(ctx, name, req)
		if err != nil {
			return err
		}
		if code != 0 {
			return newError(CodeInvalid, "", "the step %q ended with the exit code %d. The end of its output: %s", st.Title, code, tailText(out, personalTail))
		}
	}
	return nil
}

// tailText returns the end of the output of a program in a sandbox as one
// line for a message.
func tailText(out []byte, n int) string {
	if len(out) > n {
		out = out[len(out)-n:]
		for len(out) > 0 && !utf8.RuneStart(out[0]) {
			out = out[1:]
		}
	}
	text := strings.Join(strings.Fields(string(out)), " ")
	if text == "" {
		return "(no output)"
	}
	return cleanText(text, n)
}

// runCommand runs a command with no terminal in the sandbox key, and returns
// the end of its output and its exit code.
func (m *manager) runCommand(ctx context.Context, key string, req ExecRequest) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, personalStep)
	defer cancel()
	x, err := m.exec(ctx, key, req)
	if err != nil {
		return nil, 0, err
	}
	conn, err := m.attach(ctx, x.ID)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	out := &tailBuffer{}
	code := demuxHelperFrames(net.Conn(conn), out, func(b []byte) { _, _ = out.Write(b) }, nil)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return out.bytes(), 0, newError(CodeUnavailable, "", "a step of the personal setup took more than %s. The end of its output: %s", personalStep, tailText(out.bytes(), personalTail))
	case ctx.Err() != nil:
		return nil, 0, ctx.Err()
	case code < 0:
		return out.bytes(), 0, newError(CodeUnavailable, "", "the connection to the sandbox of the personal setup closed")
	}
	return out.bytes(), code, nil
}

// tailBuffer keeps the last bytes of an output.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tailBuffer) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, b...)
	if n := len(t.buf) - 2*personalTail; n > 2*personalTail {
		t.buf = slices.Clone(t.buf[n:])
	}
	return len(b), nil
}

func (t *tailBuffer) bytes() []byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.buf)
}

// savePersonal stops the setup sandbox name and saves it as an image.
func (m *manager) savePersonal(ctx context.Context, name, base, key string, labels map[string]string, progress func(string)) (*templates.Template, error) {
	op, err := m.stop(ctx, name, helperStopTimeout)
	if err != nil {
		return nil, err
	}
	if err := m.waitOp(ctx, op.ID); err != nil {
		return nil, err
	}
	e, xerr := m.lookup(name)
	if xerr != nil {
		return nil, xerr
	}
	if err := lockEntry(ctx, e); err != nil {
		return nil, err
	}
	defer unlockEntry(e)
	sb, _ := m.snapshot(e)
	exp, xerr := m.saveExporter(sb)
	if xerr != nil {
		return nil, xerr
	}
	digest := strings.TrimPrefix(sb.Template.Digest, "sha256:")
	ref := personalRepo + personalName(base) + ":" + key + "-" + digest[:min(8, len(digest))]
	// The sandbox has no workspace of the user, and the working folder of the
	// image can be the home folder.
	t, _, err := m.saveLayer(ctx, e, exp, ref, SaveRequest{IncludeWorkspace: true, labels: labels, createdBy: "sandpit personal setup"}, nil, progress)
	return t, err
}

// personalName returns the repository name of a personal image on base: the
// last part of the name of base.
func personalName(base string) string {
	const other = "template"
	n, err := imageref.Normalise(base)
	if err != nil {
		return other
	}
	n, _, _ = strings.Cut(path.Base(n), "@")
	n, _, _ = strings.Cut(n, ":")
	if n == "" || n == "." || n == "/" || len(n) > 64 {
		return other
	}
	return n
}

// dropPersonal removes the older personal images for the same base image and
// user (the label base), and the official templates on them, when no sandbox
// uses them: a change of the setup would else leave one image each time. An
// error only leaves an image, which a template prune removes.
func (m *manager) dropPersonal(now *templates.Template, base string) {
	for _, t := range m.tpl.List() {
		if t.Digest == now.Digest || t.Kit != nil || t.Config.Labels[labelPersonalBase] != base ||
			t.Config.Labels[labelPersonalKey] == now.Config.Labels[labelPersonalKey] && !strings.HasPrefix(t.Ref, personalRepo) {
			continue
		}
		made := func(ref string) bool {
			_, _, official := officialtemplates.ParseRef(ref)
			return official || strings.HasPrefix(ref, personalRepo)
		}
		if len(t.Refs) == 0 || slices.ContainsFunc(t.Refs, func(ref string) bool { return !made(ref) }) {
			continue // a template that the user saved
		}
		if err := m.tpl.Remove(t.Digest, m.digestInUse); err != nil && !errors.Is(err, templates.ErrInUse) {
			m.log.Info("cannot remove an old personal image", "template", t.ID, "err", cleanText(err.Error(), maxErrText))
		}
	}
}
