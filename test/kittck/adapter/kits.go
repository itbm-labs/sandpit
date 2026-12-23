package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// kitOperand is one kit operand of create or recreate.
type kitOperand struct {
	// operand is the text of the suite.
	operand string
	// folder is the kit folder, or nil for a kit reference.
	folder *kits.Folder
	// tag is the reference of a versioned folder (see versionTag), or "".
	tag string
}

// versionedFolder matches the name of a versioned kit folder, NAME-vN.
var versionedFolder = regexp.MustCompile(`^([a-z0-9]+(?:[._-][a-z0-9]+)*)-v([0-9]{1,9})$`)

// openOperand returns the kit operand k: a kit folder or a descriptor file
// on this computer, or else a kit reference.
func openOperand(k string) (*kitOperand, error) {
	op := &kitOperand{operand: k}
	if !strings.HasPrefix(k, "/") && !strings.HasPrefix(k, ".") {
		return op, nil
	}
	p, err := filepath.Abs(k)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the kit folder %s does not exist", termtext.OneLine(k, 200))
		}
		return nil, err
	}
	if op.folder, err = kits.OpenFolder(p); err != nil {
		return nil, err
	}
	op.tag = versionTag(op.folder.Dir)
	return op, nil
}

// versionTag returns sandpit.invalid/kit/NAME:vN for the kit folder
// NAME-vN when its parent folder also has a folder NAME-vM for another M.
// Two such folders are two versions of one kit: they get one repository,
// so the kit identity of Sandpit (the repository) is the same. A
// default build reference has the folder name in the repository, so it
// would make two kits.
func versionTag(dir string) string {
	m := versionedFolder.FindStringSubmatch(filepath.Base(dir))
	if m == nil {
		return ""
	}
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		return ""
	}
	for _, e := range entries {
		o := versionedFolder.FindStringSubmatch(e.Name())
		if e.IsDir() && o != nil && o[1] == m[1] && o[2] != m[2] {
			return kits.BuildRepository + "/" + m[1] + ":v" + m[2]
		}
	}
	return ""
}

// declares tells if the kit folder declares the argument name. A kit
// reference declares no argument that the adapter can see.
func (op *kitOperand) declares(name string) bool {
	if op.folder == nil || op.folder.Descriptor == nil {
		return false
	}
	_, ok := op.folder.Descriptor.Args[name]
	return ok
}

// splitArgs gives each argument of the suite to the kits that declare it.
// The suite gives one flat list for the whole kit set. An argument that no
// kit folder declares goes to each kit reference, which the daemon checks.
// With no kit reference, no kit can take it, and the adapter drops it.
func splitArgs(ops []*kitOperand, args map[string]string) (perKit []map[string]string, dropped []string) {
	perKit = make([]map[string]string, len(ops))
	names := make([]string, 0, len(args))
	for n := range args {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		owners := 0
		for i, op := range ops {
			if op.declares(n) {
				perKit[i] = setArg(perKit[i], n, args[n])
				owners++
			}
		}
		if owners > 0 {
			continue
		}
		for i, op := range ops {
			if op.folder == nil {
				perKit[i] = setArg(perKit[i], n, args[n])
				owners++
			}
		}
		if owners == 0 {
			dropped = append(dropped, n)
		}
	}
	return perKit, dropped
}

func setArg(m map[string]string, name, value string) map[string]string {
	if m == nil {
		m = map[string]string{}
	}
	m[name] = value
	return m
}

// resolveKits returns the kit list of the daemon for the kit operands and
// the arguments. It builds each kit folder with "sandpit kit build": the
// build arguments of a folder go to the build, the other arguments to the
// create. The CLI keeps a record of each build, so the same folder with the
// same build arguments builds once.
func (a *adapter) resolveKits(ctx context.Context, operands []string, args map[string]string) ([]api.KitRefArgs, error) {
	ops := make([]*kitOperand, 0, len(operands))
	for _, k := range operands {
		op, err := openOperand(k)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	perKit, dropped := splitArgs(ops, args)
	if len(dropped) > 0 {
		fmt.Fprintf(a.stderr, "%sno kit declares the arguments %s; the adapter does not give them\n", prefix, termtext.OneLine(strings.Join(dropped, ", "), 400))
	}
	out := make([]api.KitRefArgs, 0, len(ops))
	for i, op := range ops {
		ref := op.operand
		runtime := map[string]string{}
		build := map[string]string{}
		for n, v := range perKit[i] {
			if op.folder != nil && op.folder.IsBuildArg(n) {
				build[n] = v
			} else {
				runtime[n] = v
			}
		}
		if op.folder != nil {
			var err error
			if ref, err = a.buildKit(ctx, op, build); err != nil {
				return nil, err
			}
		}
		k := api.KitRefArgs{Ref: ref}
		if len(runtime) > 0 {
			k.Args = &runtime
		}
		out = append(out, k)
	}
	return out, nil
}

// buildKit builds the kit folder of op with "sandpit kit build" and returns
// the reference of the kit.
func (a *adapter) buildKit(ctx context.Context, op *kitOperand, buildArgs map[string]string) (string, error) {
	args := []string{"--no-input", "-q", "kit", "build"}
	if op.tag != "" {
		args = append(args, "-t", op.tag)
	}
	if base := a.getenv(envBase); base != "" {
		args = append(args, "--base", base)
	}
	names := make([]string, 0, len(buildArgs))
	for n := range buildArgs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		args = append(args, "--arg", n+"="+buildArgs[n])
	}
	args = append(args, op.folder.Dir)
	out, err := a.cli.output(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("cannot build the kit folder %s: %w", termtext.OneLine(op.folder.Dir, 300), err)
	}
	ref := lastLine(out)
	if ref == "" {
		return "", fmt.Errorf("sandpit kit build %s printed no kit reference", termtext.OneLine(op.folder.Dir, 300))
	}
	return ref, nil
}

// lastLine returns the last line of out that is not empty.
func lastLine(out []byte) string {
	last := ""
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 4096), maxCLIOutput)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			last = l
		}
	}
	return last
}

// fullType returns the full form of a capability type.
func fullType(t string) string {
	if full, err := kits.FullType(t); err == nil {
		return full
	}
	return t
}

// claimLimit returns the types of SANDPIT_KIT_TCK_CLAIM in the full form,
// or nil when the variable is not set.
func claimLimit(getenv func(string) string) (map[string]bool, error) {
	v := strings.TrimSpace(getenv(envClaim))
	if v == "" {
		return nil, nil
	}
	out := map[string]bool{}
	for _, t := range strings.Split(v, ",") {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if !validType(t) {
			return nil, fmt.Errorf("%s has a value that is not a capability type: %s", envClaim, termtext.OneLine(t, 80))
		}
		out[fullType(t)] = true
	}
	return out, nil
}

// claims returns the types that the adapter claims (full form, sorted),
// and the types of the daemon that the claim limit holds back. Each create
// and recreate turns the held types off.
func (a *adapter) claims(ctx context.Context) (claimed, withheld []string, err error) {
	info, err := a.d.SystemInfo(ctx)
	if err != nil {
		return nil, nil, err
	}
	limit, err := claimLimit(a.getenv)
	if err != nil {
		return nil, nil, err
	}
	if info.KitCapabilities == nil {
		return nil, nil, errors.New("the daemon claims no kit capability types; it has no kit support")
	}
	for _, t := range *info.KitCapabilities {
		full := fullType(t)
		if limit != nil && !limit[full] {
			withheld = append(withheld, full)
			continue
		}
		claimed = append(claimed, full)
	}
	sort.Strings(claimed)
	sort.Strings(withheld)
	return slices.Compact(claimed), slices.Compact(withheld), nil
}

// mergeTypes returns the types of the lists in the full form, sorted, with
// no type twice.
func mergeTypes(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		for _, t := range l {
			out = append(out, fullType(t))
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}
