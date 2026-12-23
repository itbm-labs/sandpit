package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

const (
	// workloadAgent is the agent of each sandbox. A sandbox with kits gets
	// its image and its workload from the workload kit, so the agent is
	// the plain shell.
	workloadAgent = "shell"
	// maxHostFile is the largest file that host-mount-read reads.
	maxHostFile = 16 << 20
	// statusWait is the longest time that status waits for a sandbox in a
	// transition (starting, stopping) to settle.
	statusWait = 2 * time.Minute
)

// capabilities prints the types that the adapter claims, one on each
// line, in the full form.
func (a *adapter) capabilities(ctx context.Context) error {
	claimed, _, err := a.claims(ctx)
	if err != nil {
		return err
	}
	for _, t := range claimed {
		fmt.Fprintln(a.stdout, t)
	}
	return nil
}

// newName returns a sandbox name for a create with no --name. It is not
// 12 hex digits, which Sandpit keeps for sandbox IDs.
func newName() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "kit-tck-a" + hex.EncodeToString(b[:])
}

// kvMap returns the pairs as a map.
func kvMap(list []kv) map[string]string {
	m := make(map[string]string, len(list))
	for _, p := range list {
		m[p.Name] = p.Value
	}
	return m
}

// create makes and starts a sandbox from the kits, and prints its name.
func (a *adapter) create(ctx context.Context, inv *invocation) error {
	o := &inv.Create
	if m := o.WorkspaceMode; m != "" && m != "internal" {
		// Sandpit puts the workspace of a direct or clone sandbox at the
		// host path, not at the working folder of the image, and has no
		// kit sandbox without a workspace. The contract asks for this
		// exact text, before any work.
		return &refusedError{msg: "unsupported workspace mode: " + m}
	}
	name := o.Name
	if name == "" {
		name = newName()
	}
	switch _, err := a.d.GetSandbox(ctx, name); {
	case err == nil:
		return fmt.Errorf("a sandbox with the name %s exists; remove it first", name)
	case !client.IsNotFound(err):
		return err
	}
	_, withheld, err := a.claims(ctx)
	if err != nil {
		return err
	}
	rejects := mergeTypes(o.Rejects, withheld)
	args := kvMap(o.Args)
	refs, err := a.resolveKits(ctx, inv.Kits, args)
	if err != nil {
		return err
	}
	if err := a.bindSecret(ctx); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			a.discard(ctx, name)
		}
	}()
	opts, err := a.kitOptions(name, o)
	if err != nil {
		return err
	}
	if err := a.grant(ctx, refs, rejects); err != nil {
		return withOperands(err, inv.Kits, refs)
	}
	start := o.ClipboardIsolated == ""
	mode := api.WorkspaceMode("mountless")
	req := api.SandboxCreate{
		Agent:      workloadAgent,
		Name:       &name,
		Kits:       &refs,
		Mode:       &mode,
		Start:      &start,
		KitOptions: opts,
	}
	if len(rejects) > 0 {
		req.RejectCapabilities = &rejects
	}
	if len(o.Env) > 0 {
		env := kvMap(o.Env)
		req.Env = &env
	}
	op, err := a.d.CreateSandbox(ctx, req)
	if err != nil {
		return withOperands(err, inv.Kits, refs)
	}
	if _, err := a.d.Wait(ctx, op.Id); err != nil {
		return withOperands(err, inv.Kits, refs)
	}
	if !start {
		if err := a.bindClipboard(ctx, name, o.ClipboardIsolated); err != nil {
			return err
		}
	}
	rec := &record{Name: name, Kits: inv.Kits, Refs: refNames(refs), Args: args, Rejects: rejects}
	if err := a.st.save(rec); err != nil {
		return err
	}
	done = true
	fmt.Fprintln(a.stdout, name)
	return nil
}

// grant stores a kit grant for the kits, so that the create or the
// recreate needs no approval: the suite cannot answer one. The grant
// covers exactly the permissions of the kits with the arguments and the
// types that are turned off.
func (a *adapter) grant(ctx context.Context, refs []api.KitRefArgs, rejects []string) error {
	req := api.KitGrantRequest{Kits: refs}
	r := slices.Clone(rejects)
	if r == nil {
		r = []string{}
	}
	req.RejectCapabilities = &r
	_, err := a.d.PutKitGrant(ctx, req)
	return err
}

// discard removes what a failed create left: the sandbox, if the daemon
// kept it, and the state and the host files of the adapter.
func (a *adapter) discard(ctx context.Context, name string) {
	ctx = context.WithoutCancel(ctx)
	if _, err := a.d.GetSandbox(ctx, name); err == nil {
		if op, err := a.d.RemoveSandbox(ctx, name, true); err == nil {
			_, _ = a.d.Wait(ctx, op.Id)
		}
	}
	_ = a.st.remove(name)
}

// recreate makes the root disk of the sandbox again. With kits, the kits
// replace the kits of the sandbox. The arguments replace the values of the
// same name. A list of selection-policy applies now.
func (a *adapter) recreate(ctx context.Context, inv *invocation) error {
	rec, err := a.mustLoad(inv.ID)
	if err != nil {
		return err
	}
	operands := rec.Kits
	if len(inv.Kits) > 0 {
		operands = inv.Kits
	}
	args := map[string]string{}
	for n, v := range rec.Args {
		args[n] = v
	}
	for _, p := range inv.Args {
		args[p.Name] = p.Value
	}
	refs, err := a.resolveKits(ctx, operands, args)
	if err != nil {
		return err
	}
	rejects := rec.Rejects
	var send *[]string
	if rec.Policy != nil {
		_, withheld, err := a.claims(ctx)
		if err != nil {
			return err
		}
		rejects = mergeTypes(*rec.Policy, withheld)
		r := slices.Clone(rejects)
		if r == nil {
			r = []string{}
		}
		send = &r
	}
	if err := a.grant(ctx, refs, rejects); err != nil {
		return withOperands(err, operands, refs)
	}
	op, err := a.d.RecreateSandbox(ctx, inv.ID, api.SandboxRecreate{Kits: &refs, RejectCapabilities: send})
	if err != nil {
		return withOperands(err, operands, refs)
	}
	if _, err := a.d.Wait(ctx, op.Id); err != nil {
		return withOperands(err, operands, refs)
	}
	rec.Kits, rec.Refs, rec.Args, rec.Rejects, rec.Policy = operands, refNames(refs), args, rejects, nil
	return a.st.save(rec)
}

// refNames returns the references of the kit list.
func refNames(refs []api.KitRefArgs) []string {
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.Ref)
	}
	return out
}

// mustLoad returns the record of the sandbox name, or an error when the
// adapter did not make the sandbox.
func (a *adapter) mustLoad(name string) (*record, error) {
	rec, err := a.st.load(name)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, fmt.Errorf("the adapter has no state for the sandbox %s; it did not make it", name)
	}
	return rec, nil
}

// selectionPolicy records the types to turn off at the next recreate. A
// start keeps the selection of the sandbox.
func (a *adapter) selectionPolicy(name string, rejects []string) error {
	rec, err := a.mustLoad(name)
	if err != nil {
		return err
	}
	r := mergeTypes(rejects)
	if r == nil {
		r = []string{}
	}
	rec.Policy = &r
	return a.st.save(rec)
}

// simple runs "sandpit VERB NAME" for stop and start.
func (a *adapter) simple(ctx context.Context, verb, name string) error {
	_, err := a.cli.output(ctx, "--no-input", verb, name)
	return err
}

// exec runs a command in the sandbox with "sandpit exec", with no
// terminal and no standard input, and returns its exit code.
func (a *adapter) exec(ctx context.Context, inv *invocation) error {
	args := []string{"--no-input", "exec"}
	if inv.Cwd != "" {
		args = append(args, "-w", inv.Cwd)
	}
	for _, e := range inv.Env {
		args = append(args, "-e", e.Name+"="+e.Value)
	}
	args = append(args, inv.ID, "--")
	args = append(args, inv.Argv...)
	code, err := a.cli.stream(ctx, a.stdout, a.stderr, args...)
	if err != nil {
		return err
	}
	if code != 0 {
		return exitCode(code)
	}
	return nil
}

// rm removes the sandbox. Its block volumes stay. A sandbox that does not
// exist is not an error, so a second rm of the suite succeeds.
func (a *adapter) rm(ctx context.Context, name string) error {
	switch _, err := a.d.GetSandbox(ctx, name); {
	case client.IsNotFound(err):
	case err != nil:
		return err
	default:
		if _, err := a.cli.output(ctx, "--no-input", "rm", "-f", name); err != nil {
			return err
		}
	}
	return a.st.remove(name)
}

// waitIdle connects one client session to the sandbox and disconnects it.
// Sandpit has no auto-stop after the last session, so there is no grace
// period to wait for.
func (a *adapter) waitIdle(ctx context.Context, name string) error {
	sb, err := a.d.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	if sb.State != api.SandboxStateRunning {
		return nil
	}
	code, err := a.cli.stream(ctx, io.Discard, a.stderr, "--no-input", "exec", name, "--", "true")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the session of wait-idle exited with %d", code)
	}
	return nil
}

// status prints running or stopped. It reads the state of the daemon and
// never starts the sandbox. It waits for a transition to end.
func (a *adapter) status(ctx context.Context, name string) error {
	deadline := time.Now().Add(statusWait)
	for {
		sb, err := a.d.GetSandbox(ctx, name)
		if err != nil {
			return err
		}
		switch sb.State {
		case api.SandboxStateRunning:
			fmt.Fprintln(a.stdout, "running")
			return nil
		case api.SandboxStateStopped:
			fmt.Fprintln(a.stdout, "stopped")
			return nil
		case api.SandboxStateError:
			msg := ""
			if sb.Error != nil {
				msg = ": " + *sb.Error
			}
			return fmt.Errorf("the sandbox %s is in the error state%s", name, msg)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the sandbox %s stays in the state %s", name, sb.State)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// volumes returns the kit volumes of the sandbox name. The daemon keeps
// them by sandbox name, also after the sandbox is removed.
func (a *adapter) volumes(ctx context.Context, name string) ([]api.Volume, error) {
	n := name
	return a.d.ListVolumes(ctx, &api.ListVolumesParams{Sandbox: &n})
}

// volumePaths prints the guest paths of the block volumes of the sandbox
// name as a JSON array.
func (a *adapter) volumePaths(ctx context.Context, name string) error {
	list, err := a.volumes(ctx, name)
	if err != nil {
		return err
	}
	out := []string{}
	for _, v := range list {
		if v.Storage == api.VolumeStorageBlock && v.Sandbox == name {
			out = append(out, v.Path)
		}
	}
	sort.Strings(out)
	return a.printJSON(slices.Compact(out))
}

// volumeRm removes the volumes of the sandbox name: all of them, or the
// one at the guest path p.
func (a *adapter) volumeRm(ctx context.Context, name, p string) error {
	list, err := a.volumes(ctx, name)
	if err != nil {
		return err
	}
	var ids []string
	for _, v := range list {
		if v.Sandbox == name && (p == "" || v.Path == p) {
			ids = append(ids, v.Name)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	args := append([]string{"--no-input", "kit", "volumes", "rm", "--sandbox", name}, ids...)
	_, err = a.cli.output(ctx, args...)
	return err
}

// hostMount is a host folder of host-mounts, in the form of the suite.
type hostMount struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	HostPath string `json:"hostPath"`
}

// hostMounts prints the host folders of the kit identity of the kit
// operand as a JSON array.
func (a *adapter) hostMounts(ctx context.Context, operand string) error {
	refs, err := a.resolveKits(ctx, []string{operand}, nil)
	if err != nil {
		return err
	}
	ref := refs[0].Ref
	list, err := a.d.ListHostMounts(ctx, &api.ListHostMountsParams{Ref: &ref})
	if err != nil {
		return err
	}
	out := []hostMount{}
	for _, h := range list {
		out = append(out, hostMount{ID: h.Id, Path: h.Path, HostPath: h.HostPath})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return a.printJSON(out)
}

// findHostMount returns the host folder with the ID, or nil.
func (a *adapter) findHostMount(ctx context.Context, id string) (*api.HostMount, error) {
	list, err := a.d.ListHostMounts(ctx, nil)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Id == id {
			return &list[i], nil
		}
	}
	return nil, nil
}

// hostMountRead prints the file rel of the host folder with the ID. It
// opens the file in the folder with os.Root, so a link in the folder
// cannot point the read out of it.
func (a *adapter) hostMountRead(ctx context.Context, id, rel string) error {
	h, err := a.findHostMount(ctx, id)
	if err != nil {
		return err
	}
	if h == nil {
		return fmt.Errorf("no host folder has the ID %s", id)
	}
	root, err := os.OpenRoot(h.HostPath)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", termtext.OneLine(rel, 200))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxHostFile+1))
	if err != nil {
		return err
	}
	if len(data) > maxHostFile {
		return fmt.Errorf("%s is larger than %d bytes", termtext.OneLine(rel, 200), maxHostFile)
	}
	_, err = a.stdout.Write(data)
	return err
}

// hostMountRm removes the host folder with the ID. A folder that does not
// exist is not an error.
func (a *adapter) hostMountRm(ctx context.Context, id string) error {
	h, err := a.findHostMount(ctx, id)
	if err != nil || h == nil {
		return err
	}
	_, err = a.cli.output(ctx, "--no-input", "kit", "host-mounts", "rm", id)
	return err
}

// selectionOut is the output of selection: the selection record and the
// grant surface of the kit state of the daemon.
type selectionOut struct {
	Selection struct {
		Selected []map[string]any `json:"selected"`
		Skipped  []map[string]any `json:"skipped"`
	} `json:"selection"`
	Surface map[string]any `json:"surface"`
}

// selection prints the selection record and the grant surface of the
// sandbox. The adapter translates the record of the daemon; it does not
// select again. The daemon names each kit by its reference, and a built
// kit folder has the reference of its build. The suite knows the kit by
// its operand, so the adapter puts the operand in place of the reference.
func (a *adapter) selection(ctx context.Context, name string) error {
	rec, err := a.st.load(name)
	if err != nil {
		return err
	}
	k, err := a.d.SandboxKit(ctx, name)
	if err != nil {
		return err
	}
	var out selectionOut
	out.Selection.Selected, out.Selection.Skipped = []map[string]any{}, []map[string]any{}
	out.Surface = map[string]any{}
	if k.Selection != nil {
		if k.Selection.Selected != nil {
			out.Selection.Selected = *k.Selection.Selected
		}
		if k.Selection.Skipped != nil {
			out.Selection.Skipped = *k.Selection.Skipped
		}
	}
	if k.Surface != nil {
		out.Surface = *k.Surface
	}
	names := operandNames(rec)
	renameKits(out.Selection.Selected, names)
	renameKits(out.Selection.Skipped, names)
	return a.printJSON(out)
}

// operandNames maps each kit reference of the record to its kit operand.
// It also maps the normalised form of the reference, which the daemon
// keeps (for example docker.io/library/NAME:latest for NAME).
func operandNames(rec *record) map[string]string {
	names := map[string]string{}
	if rec == nil || len(rec.Refs) != len(rec.Kits) {
		return names
	}
	for i, ref := range rec.Refs {
		names[ref] = rec.Kits[i]
		if r, err := kits.ParseRef(ref); err == nil && r.Image != "" {
			names[r.Image] = rec.Kits[i]
		}
	}
	return names
}

// operandError is an error of the daemon with the kit operands in place of
// the kit references in its text. The suite finds the kit that a refusal
// names by its operand (Kit Specification, SPEC-v3 §7.1.2). The error of
// the daemon stays in the chain, so the exit code does not change.
type operandError struct {
	err error
	msg string
}

func (e *operandError) Error() string { return e.msg }

func (e *operandError) Unwrap() error { return e.err }

// withOperands returns err with the kit operand in place of each kit
// reference of refs in its text. operands and refs have the same order.
// It returns err itself when the text names no kit reference.
func withOperands(err error, operands []string, refs []api.KitRefArgs) error {
	if err == nil {
		return nil
	}
	names := operandNames(&record{Kits: operands, Refs: refNames(refs)})
	for ref, op := range names {
		if ref == op {
			delete(names, ref)
		}
	}
	msg := replaceRefs(err.Error(), names)
	if msg == err.Error() {
		return err
	}
	return &operandError{err: err, msg: msg}
}

// replaceRefs puts names[ref] in place of each whole kit reference ref in
// s. A reference is whole when no reference character is next to it; a
// ":" or a "." after it that ends a sentence or a clause also ends it. The
// longest reference that matches at a place wins.
func replaceRefs(s string, names map[string]string) string {
	if len(names) == 0 {
		return s
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		if k != "" {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	var b strings.Builder
	for i := 0; i < len(s); {
		k := ""
		if i == 0 || !refChar(s[i-1]) {
			for _, c := range keys {
				if strings.HasPrefix(s[i:], c) && refEnd(s, i+len(c)) {
					k = c
					break
				}
			}
		}
		if k == "" {
			b.WriteByte(s[i])
			i++
			continue
		}
		b.WriteString(names[k])
		i += len(k)
	}
	return b.String()
}

// refEnd tells if a kit reference can end at the byte j of s.
func refEnd(s string, j int) bool {
	switch {
	case j >= len(s) || !refChar(s[j]):
		return true
	case s[j] == ':' || s[j] == '.':
		return j+1 >= len(s) || !refChar(s[j+1])
	}
	return false
}

// refChar tells if c can be part of a kit reference.
func refChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("._-/:@+", c) >= 0
}

// renameKits puts the kit operand in place of the kit reference in the
// selection records: the kit of the record, its source and the sources of
// its members. A source of another kit (publisher metadata of a kit that
// copies requests from another kit) stays as it is.
func renameKits(records []map[string]any, names map[string]string) {
	rename := func(m map[string]any) {
		if k, ok := m["kit"].(string); ok {
			if n, ok := names[k]; ok {
				m["kit"] = n
			}
		}
	}
	for _, r := range records {
		rename(r)
		if src, ok := r["source"].(map[string]any); ok {
			rename(src)
		}
		if list, ok := r["memberSources"].([]any); ok {
			for _, v := range list {
				if src, ok := v.(map[string]any); ok {
					rename(src)
				}
			}
		}
	}
}

// printJSON prints v as JSON on one line.
func (a *adapter) printJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(a.stdout, string(data))
	return err
}
