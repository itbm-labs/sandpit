package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Kit build.
//
// sandpit kit build makes a kit from a kit folder on this computer with the
// builder of builder.go. The builder sandbox runs docker buildx build with
// the pinned kit frontend (kits.Frontend), and writes the kit as the tar
// file of an OCI layout. The CLI copies the file out and sends it to the
// daemon with a template import of an OCI layout. The daemon keeps an
// image with a kit descriptor as a kit. The steps are the same for the
// local daemon and for a remote daemon.
//
// A --kit value that is a folder (it starts with "." or "/") builds the
// folder first, in run, create, recreate, kit inspect and kit grant.
//
// The file kit-builds.json in the data folder of the CLI records each
// build: the build key (the digest of the folder, the descriptor file, the
// build arguments and the frontend), the daemon, the reference and the
// digest of the kit. A build with the same key on the same daemon uses the
// kit in the kit store when the store still has it with that digest.

// Limits of kit-builds.json.
const (
	// maxKitBuildsFile is the largest kit-builds.json that the CLI reads.
	maxKitBuildsFile = 4 << 20
	// maxKitBuilds is the largest number of builds that the file keeps.
	// The oldest go first.
	maxKitBuilds = 256
)

// kitBuildScript is the build command in the builder sandbox. The values
// go as arguments of sh, not into the script, so that no value can change
// the script. The arguments are the descriptor file, the frontend, the
// storage driver for Docker (or "") and then the arguments of buildx.
//
// The Docker Engine of the builder starts on the first use of its socket.
// When the third argument is set and the engine has not started, the
// script writes a Docker configuration file with that storage driver
// first (kitSetStorage). When the engine uses the classic image store,
// the docker driver of buildx cannot write an OCI layout, so the script
// makes a builder with the docker-container driver, or uses the one of an
// earlier build in the same builder sandbox.
const kitBuildScript = `set -e
file="$1"; syntax="$2"; storage="$3"; shift 3
if [ -n "$storage" ] && [ ! -e /var/run/docker.pid ]; then
  if grep -qs '^{"storage-driver": "'"$storage"'"}$' /etc/docker/daemon.json; then
    : # An earlier build in this builder wrote it.
  elif [ -e /etc/docker/daemon.json ]; then
    echo "The builder template has /etc/docker/daemon.json, so Docker keeps its storage driver." >&2
  else
    mkdir -p /etc/docker
    printf '{"storage-driver": "%s"}\n' "$storage" > /etc/docker/daemon.json
  fi
fi
if ! docker info --format '{{json .DriverStatus}}' | grep -q io.containerd.snapshotter; then
  if ! docker buildx use sandpit-kit 2>/dev/null; then
    echo "The Docker Engine of the builder uses the classic image store. Making a BuildKit container builder..." >&2
    docker buildx create --name sandpit-kit --driver docker-container --use >/dev/null
  fi
  docker buildx inspect --bootstrap sandpit-kit >/dev/null
fi
docker buildx build --progress=plain -f "/work/$file" --build-arg "BUILDKIT_SYNTAX=$syntax" \
  --provenance=false --sbom=false --output type=oci,dest=` + builderImage + `,tar=true "$@" /work`

// kitSetStorage is the storage driver of Docker in the builder of a kit
// with the kind set. The frontend merges the kits of a set with the merge
// and diff operations of BuildKit. With the overlayfs snapshotter, these
// operations read the extended attribute trusted.overlay.redirect, and
// gVisor does not support that attribute. The native snapshotter copies
// the files instead, so it is slower, but it works everywhere. The other
// kinds keep the default storage driver.
const kitSetStorage = "native"

// kitBuildOpts are the options of a kit build.
type kitBuildOpts struct {
	// dir is the kit folder or the descriptor file, as the user gave it.
	dir string
	// commit is the commit of a Git source, or "" (kitgit.go).
	commit string
	// cache is kitFolder.cache.
	cache []string
	// tag is the reference of the kit, or "" for the default reference
	// (kitTag).
	tag string
	// args are the build arguments, by the names of the kit arguments.
	args map[string]string
	// layout is the folder for a copy of the kit as an OCI layout, or "".
	layout string
	// base is the template of the builder sandbox, or "" for the default
	// (builderTemplate).
	base    string
	keep    bool
	noCache bool
	// noKeepFlag and keepCmd are the ones of the buildJob.
	noKeepFlag bool
	keepCmd    []string
}

// setKeepCmd sets keepCmd for a build of the kit src by a command with no flag
// --keep. The argument values are private, so the command has only their
// names.
func (o *kitBuildOpts) setKeepCmd(src string) {
	o.noKeepFlag, o.keepCmd = true, []string{"sandpit", "kit", "build", "--keep"}
	if o.base != "" {
		o.keepCmd = append(o.keepCmd, "--base", oneLine(o.base))
	}
	for _, name := range slices.Sorted(maps.Keys(o.args)) {
		o.keepCmd = append(o.keepCmd, "--arg", name+"=VALUE")
	}
	o.keepCmd = append(o.keepCmd, oneLine(src))
}

// builtKit is the result of a kit build.
type builtKit struct {
	// ref is the normalised reference of the kit.
	ref string
	// kit is the kit in the kit store, or nil.
	kit *api.Kit
	// cached tells that the CLI used the kit of an earlier build.
	cached bool
	// layout is the folder of the OCI layout, or "".
	layout string
}

func (a *app) kitBuildCmd() *cobra.Command {
	var o kitBuildOpts
	var argList []string
	cmd := &cobra.Command{
		Use:   "build [-t NAME:TAG] [--arg NAME=VALUE...] [--layout OUT] DIR|URL",
		Short: "Build a kit from a kit folder",
		Long: `Build builds a kit image from the kit folder DIR, so that the host needs no
Docker. DIR is a folder with a kit descriptor, or the descriptor file. In a
folder, build uses NAME.yaml, where NAME is the name of the folder. If that
file does not exist, build uses the only descriptor in the folder.

For a kit in a Git repository, give a URL: https://HOST/PATH#REF or
https://HOST/PATH#ref=REF&path=FOLDER (also with ssh://, or git@HOST:PATH).
REF is a branch, a tag or a full commit. Build gets the commit with the git
program and your logins, and runs nothing of the repository on this
computer. Only a full commit always gives the same kit. The reference of
the kit is then sandpit.invalid/kit/NAME:COMMIT-HASH.

Build makes a builder sandbox from the base template, copies DIR into it
and runs docker buildx build with the kit frontend of the Kit
Specification. The frontend builds the content recipe, checks the kit and
adds the descriptor to the image. A set (kind: set) gets the kits that it
names and becomes one workload or mixin kit. Then build copies the kit out
to this computer and sends it to the kit store of the daemon. The daemon
keeps the builder sandbox with the build cache for the next build of DIR
(see sandpit template cache). The builder sandbox uses the network policy
of the host, so the policy must allow Docker Hub (for the frontend) and the
registries of the images that the kit uses.

Without -t, the kit gets the reference sandpit.invalid/kit/NAME:HASH. HASH
comes from the content of DIR, the descriptor file, the build arguments
and the frontend. The CLI records each build in kit-builds.json in its data
folder. When the kit store still has the kit of an earlier build with the
same content, arguments and reference, build uses that kit and does not
build again. Use --no-cache to build again. A build with --layout, and a
set that names a kit without a digest, always build again.

--arg gives a build argument of the kit (an argument with buildArg). Give
the create arguments of the kit at create, with --kit DIR,NAME=VALUE.

--layout OUT also writes the kit as an OCI layout to the folder OUT on this
computer. OUT must be empty or not exist. In the layout, the annotation
org.opencontainers.image.ref.name names the kit with the reference of -t, or
with the default reference. Tools that read the layout find the kit by this
name, for example kit-tck validate --layout OUT NAME.

You can also give a kit folder or a Git URL to --kit of run, create and recreate, and
to kit inspect and kit grant. The command then builds the kit first.`,
		Example: `  sandpit kit build ./hello
  sandpit kit build -t my-kit:1 --arg greeting=there ./hello
  sandpit kit build --layout ./out ./team
  sandpit kit build "https://github.com/acme/kits#ref=v1&path=lint"
  sandpit run shell --kit ./hello,greeting=there`,
		Args: exactArgs(1, "one kit folder DIR or one Git URL"),
		RunE: func(cmd *cobra.Command, args []string) error {
			parsed, err := parseKitBuildArgs(cmd, argList)
			if err != nil {
				return err
			}
			o.args = parsed
			from, err := a.openKitFolder(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			defer from.clean()
			o.dir, o.commit, o.cache = from.dir, from.commit, from.cache
			res, err := a.buildKit(cmd, o)
			if err != nil {
				return err
			}
			return a.printBuiltKit(res)
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&o.tag, "tag", "t", "", "reference of the kit, for example my-kit:1 (default sandpit.invalid/kit/NAME:HASH)")
	fs.StringArrayVar(&argList, "arg", nil, "build argument of the kit NAME=VALUE (repeatable)")
	fs.StringVar(&o.layout, "layout", "", "also write the kit as an OCI layout to the folder OUT on this computer")
	fs.StringVar(&o.base, "base", "", baseFlagHelp)
	fs.BoolVar(&o.keep, "keep", false, "keep the builder sandbox after the build, to look for errors")
	fs.BoolVar(&o.noCache, "no-cache", false, "build again with no build cache, also when the kit store has the kit of an earlier build")
	return cmd
}

// parseKitBuildArgs parses the values of --arg. An error names the place
// of a bad value, never the value, because it can be private.
func parseKitBuildArgs(cmd *cobra.Command, list []string) (map[string]string, error) {
	out := map[string]string{}
	for i, kv := range list {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			return nil, usagef(cmd, "bad --arg value %d: use NAME=VALUE", i+1)
		}
		if err := checkKitBuildArg(name, value); err != nil {
			return nil, usagef(cmd, "bad --arg value %d: %v", i+1, err)
		}
		if _, dup := out[name]; dup {
			return nil, usagef(cmd, "bad --arg value %d: the argument %s is given twice", i+1, name)
		}
		out[name] = value
	}
	if len(out) > kits.MaxArgs {
		return nil, usagef(cmd, "%d build arguments are given; the limit is %d", len(out), kits.MaxArgs)
	}
	return out, nil
}

// checkKitBuildArg checks the name and the value of a build argument. The
// error never has the value.
func checkKitBuildArg(name, value string) error {
	if err := kits.CheckBuildArg(name); err != nil {
		return err
	}
	if len(value) > kits.MaxArgValue {
		return fmt.Errorf("the value of %s is longer than %d bytes", name, kits.MaxArgValue)
	}
	if strings.ContainsRune(value, 0) || !utf8.ValidString(value) {
		return fmt.Errorf("the value of %s has a NUL character or bad UTF-8", name)
	}
	return nil
}

// printBuiltKit shows the result of kit build.
func (a *app) printBuiltKit(res *builtKit) error {
	switch {
	case a.jsonOut() && res.kit != nil:
		return a.printJSON(res.kit)
	case a.jsonOut():
		return a.printJSON(map[string]string{"ref": res.ref})
	case a.quiet:
		_, err := fmt.Fprintln(a.out, kitCell(res.ref))
		return err
	}
	verb := "Built"
	if res.cached {
		verb = "Using the earlier build of"
	}
	if res.kit == nil {
		_, err := fmt.Fprintf(a.out, "%s %s.\n", verb, kitCell(res.ref))
		return err
	}
	_, err := fmt.Fprintf(a.out, "%s %s (%s kit %s, %s).\n", verb, kitCell(res.ref), kitCell(string(res.kit.Kind)), kitCell(res.kit.Digest), humanSize(res.kit.SizeBytes))
	return err
}

// buildKit builds the kit folder of o, or finds the kit of an earlier
// build of the same folder.
func (a *app) buildKit(cmd *cobra.Command, o kitBuildOpts) (*builtKit, error) {
	dir, err := a.hostPath(o.dir)
	if err != nil {
		return nil, err
	}
	src, err := kits.OpenFolder(dir)
	if err != nil {
		return nil, &cmdError{msg: err.Error(), hint: "Give a kit folder with a kit descriptor, or the descriptor file."}
	}
	if err := checkFolderArgs(src, o.args); err != nil {
		return nil, usagef(cmd, "%v", err)
	}
	for _, name := range src.BuildSecrets() {
		if src.Descriptor.Args[name].Required {
			return nil, &cmdError{msg: fmt.Sprintf("the kit %s needs the build secret %s, and kit build does not support build secrets", src.File, name),
				hint: "Build the kit with docker buildx build and a BuildKit secret, then use sandpit kit pull."}
		}
		a.warnf("the kit %s declares the build secret %s; kit build does not give build secrets", clean(src.File), clean(name))
	}
	layout := ""
	if o.layout != "" {
		if layout, err = a.absPath(o.layout); err != nil {
			return nil, err
		}
		if err := checkLayoutOut(layout); err != nil {
			return nil, &cmdError{msg: err.Error()}
		}
	}
	digest, err := kits.FolderDigest(src.Dir)
	if err != nil {
		return nil, &cmdError{msg: err.Error()}
	}
	key := kits.BuildKey(digest, src.File, o.args)
	tag := o.tag
	if tag == "" {
		tag = kitTag(src.Stem, key, o.commit)
	}
	ref, err := kitBuildRef(tag)
	if err != nil {
		return nil, usagef(cmd, "bad --tag %q: %v", tag, err)
	}
	// The cache key also has the reference, because a cache entry gives
	// the kit of one reference.
	cacheKey := kits.BuildKey(key, ref, nil)

	c, err := a.client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	setting := ""
	if o.base == "" {
		setting = a.settingsFor(ctx, c).BaseImage()
	}
	if o.base, err = builderTemplate(cmd, o.base, setting); err != nil {
		return nil, err
	}
	unlock, err := a.lockKitBuild(ctx, cacheKey, src.Dir)
	if err != nil {
		return nil, err
	}
	defer unlock()

	daemon := a.daemonID(ctx, c)
	useCache := !o.noCache && layout == "" && daemon != "" && src.Pinned()
	if useCache {
		if k := a.cachedKit(ctx, c, cacheKey, daemon, ref); k != nil {
			a.infof("The kit store has the kit %s of an earlier build of %s.", clean(ref), clean(src.Dir))
			return &builtKit{ref: ref, kit: k, cached: true}, nil
		}
	}

	project := []string{src.Dir}
	if o.cache != nil {
		project = o.cache
	}
	storage, cache := "", projectCache(cacheDocker, project[0], project[1:]...)
	if src.Kind() == spec.KindSet {
		storage, cache = kitSetStorage, projectCache(cacheDockerNative, project[0], project[1:]...)
	}
	job := buildJob{
		base:       o.base,
		tag:        ref,
		want:       ref,
		keep:       o.keep,
		cache:      cache,
		tool:       "docker buildx build",
		noKeepFlag: o.noKeepFlag,
		keepCmd:    o.keepCmd,
		prepare: func(ctx context.Context, c *client.Client, name string, _ *api.Sandbox) ([]string, error) {
			if err := a.prepareBuilder(ctx, c, name, "mkdir", "-p", "/work"); err != nil {
				return nil, err
			}
			a.infof("Copying the kit folder %s...", clean(src.Dir))
			if err := a.sendTar(ctx, c, name, src.Dir, ".", "/work"); err != nil {
				return nil, fmt.Errorf("copy the kit folder: %w", err)
			}
			shArgs := []string{"sh", "-c", kitBuildScript, "sh", src.File, kits.Frontend, storage}
			names := make([]string, 0, len(o.args))
			for k := range o.args {
				names = append(names, k)
			}
			slices.Sort(names)
			for _, k := range names {
				shArgs = append(shArgs, "--build-arg", k+"="+o.args[k])
			}
			if o.noCache {
				shArgs = append(shArgs, "--no-cache")
			}
			return shArgs, nil
		},
		finish: func(ctx context.Context, c *client.Client, archive string) (*api.Operation, error) {
			if layout != "" {
				d, err := writeKitLayout(ctx, archive, layout, kitLayoutName{refName: tag, imageName: ref})
				if err != nil {
					return nil, err
				}
				a.infof("Wrote the OCI layout %s with the name %s (image %s).", layout, clean(tag), d)
			}
			return a.importFile(ctx, c, archive, ref, api.ImportTemplateParamsFormatOciLayout)
		},
	}
	a.infof("Building the kit %s from %s...", clean(ref), clean(path.Join(filepath.ToSlash(src.Dir), src.File)))
	if _, err := a.runBuildJob(ctx, c, job); err != nil {
		return nil, err
	}
	k := a.findKit(ctx, c, ref)
	if k == nil {
		return nil, &sandpitError{msg: fmt.Sprintf("the daemon did not keep %s as a kit", clean(ref)),
			hint: "The image has no kit descriptor, or the daemon is older than this CLI. Look at the build output above."}
	}
	if daemon != "" && src.Pinned() {
		a.saveKitBuild(cacheKey, daemon, ref, k.Digest)
	}
	return &builtKit{ref: ref, kit: k, layout: layout}, nil
}

// checkFolderArgs checks the build arguments against the descriptor of the
// kit folder: each one must be an argument with buildArg.
func checkFolderArgs(src *kits.Folder, args map[string]string) error {
	names := make([]string, 0, len(args))
	for k := range args {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, name := range names {
		a, ok := src.Descriptor.Args[name]
		switch {
		case !ok:
			return fmt.Errorf("the kit %s declares no argument %s", src.File, name)
		case a.BuildSecret != "":
			return fmt.Errorf("the argument %s of the kit %s is a build secret, and kit build does not support build secrets", name, src.File)
		case a.BuildArg == "":
			return fmt.Errorf("the argument %s of the kit %s is a create argument; give it at create with --kit DIR,%s=VALUE", name, src.File, name)
		}
	}
	return nil
}

// kitBuildRef checks the reference of a kit build and returns its normal
// form. It must be a registry reference with no digest.
func kitBuildRef(tag string) (string, error) {
	r, err := kits.ParseRef(tag)
	switch {
	case err != nil:
		return "", err
	case r.Kind != kits.RefRegistry:
		return "", errors.New("use a registry reference, for example my-kit:1")
	case r.Digest != "":
		return "", errors.New("the reference must not have a digest")
	}
	n, err := imageref.Normalise(tag)
	if err != nil {
		return "", err
	}
	return n, nil
}

// lockKitBuild takes the lock of the build with the key key, so that two
// sandpit commands never build the same kit at the same time. A second
// command waits, and then uses the kit of the first build.
func (a *app) lockKitBuild(ctx context.Context, key, dir string) (func(), error) {
	p, err := a.d.Paths()
	if err != nil {
		return nil, &sandpitError{msg: "cannot find the runtime folder for the build lock: " + err.Error()}
	}
	if err := paths.MakeDir(p.RuntimeDir); err != nil {
		return nil, &sandpitError{msg: "cannot make the runtime folder for the build lock: " + err.Error()}
	}
	file := filepath.Join(p.RuntimeDir, "kit-build-"+key[:16]+".lock")
	unlock, err := lockFile(ctx, file, func() {
		a.infof("Another sandpit command builds the kit folder %s. This command waits until that build ends.", clean(dir))
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &sandpitError{msg: "cannot take the build lock " + file + ": " + err.Error()}
	}
	return unlock, nil
}

// daemonID returns the ID of the daemon of c, or "" when the daemon does
// not give one. A build cache entry is for one daemon.
func (a *app) daemonID(ctx context.Context, c *client.Client) string {
	info, err := c.SystemInfo(ctx)
	if err != nil || info.DaemonId == nil {
		return ""
	}
	return *info.DaemonId
}

// kitBuild is an entry of kit-builds.json.
type kitBuild struct {
	// Key is the cache key of the build: the build key (kits.BuildKey)
	// and the reference.
	Key string `json:"key"`
	// Daemon is the ID of the daemon that has the kit.
	Daemon string `json:"daemon"`
	// Ref and Digest are the reference and the digest of the kit.
	Ref    string `json:"ref"`
	Digest string `json:"digest"`
	// BuiltAt is the time of the build.
	BuiltAt time.Time `json:"built_at"`
}

// kitBuildsDoc is the content of kit-builds.json.
type kitBuildsDoc struct {
	Builds []kitBuild `json:"builds"`
}

// cachedKit returns the kit of an earlier build with the cache key key on
// the daemon, when the kit store still has the kit with the reference ref
// and the digest of that build. It returns nil otherwise.
func (a *app) cachedKit(ctx context.Context, c *client.Client, key, daemon, ref string) *api.Kit {
	doc := a.readKitBuilds()
	i := slices.IndexFunc(doc.Builds, func(b kitBuild) bool { return b.Key == key && b.Daemon == daemon })
	if i < 0 {
		return nil
	}
	b := doc.Builds[i]
	list, err := c.ListKits(ctx)
	if err != nil {
		return nil
	}
	for j, k := range list {
		if k.Digest == b.Digest && (normalKitRef(k.Ref) == ref || slices.Contains(deref(k.Refs), ref)) {
			return &list[j]
		}
	}
	return nil
}

// kitBuildsFile returns the path of kit-builds.json, or "".
func (a *app) kitBuildsFile() string {
	p, err := a.d.Paths()
	if err != nil {
		return ""
	}
	return p.KitBuildsFile()
}

// readKitBuilds reads kit-builds.json. A file that is missing, too large
// or not valid gives no builds.
func (a *app) readKitBuilds() kitBuildsDoc {
	var doc kitBuildsDoc
	file := a.kitBuildsFile()
	if file == "" {
		return doc
	}
	f, err := os.Open(file)
	if err != nil {
		return doc
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxKitBuildsFile+1))
	if err != nil || len(data) > maxKitBuildsFile || json.Unmarshal(data, &doc) != nil {
		return kitBuildsDoc{}
	}
	return doc
}

// saveKitBuild records a build in kit-builds.json. It replaces the entry
// with the same key and daemon, and keeps at most maxKitBuilds entries.
// A write error gives only a warning: the next build then builds again.
func (a *app) saveKitBuild(key, daemon, ref, digest string) {
	file := a.kitBuildsFile()
	if file == "" {
		return
	}
	doc := a.readKitBuilds()
	doc.Builds = slices.DeleteFunc(doc.Builds, func(b kitBuild) bool { return b.Key == key && b.Daemon == daemon })
	doc.Builds = append(doc.Builds, kitBuild{Key: key, Daemon: daemon, Ref: ref, Digest: digest, BuiltAt: time.Now().UTC()})
	if n := len(doc.Builds) - maxKitBuilds; n > 0 {
		doc.Builds = doc.Builds[n:]
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err == nil {
		err = writeKitBuilds(file, append(data, '\n'))
	}
	if err != nil {
		a.warnf("cannot record the kit build in %s: %s", file, pathErrText(err))
	}
}

// writeKitBuilds writes data to file through a temporary file and a
// rename, so that a reader never sees a part of the file.
func writeKitBuilds(file string, data []byte) error {
	if err := paths.MakeDir(filepath.Dir(file)); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, file)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// checkLayoutOut checks the folder for --layout: it must not exist, or be
// an empty folder.
func checkLayoutOut(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("cannot use the layout folder %s: %s", dir, pathErrText(err))
	case !fi.IsDir():
		return fmt.Errorf("the layout folder %s is not a folder", dir)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("cannot read the layout folder %s: %s", dir, pathErrText(err))
	}
	if len(ents) > 0 {
		return fmt.Errorf("the layout folder %s is not empty", dir)
	}
	return nil
}

// kitLayoutName is the name of the kit in the OCI layout of --layout.
type kitLayoutName struct {
	// refName is the value of org.opencontainers.image.ref.name: the
	// reference of -t as the user gave it, or the default reference.
	// kit-tck validate --layout and other OCI tools find the kit in the
	// layout by this name.
	refName string
	// imageName is the value of io.containerd.image.name: the normal form
	// of the reference. The template import of Sandpit, containerd and
	// Docker read this name.
	imageName string
}

// writeKitLayout writes the OCI layout in the tar file archive to the
// folder out, and returns the digest of the image. The tar file comes from
// the builder sandbox, so layoutstage checks each file and the layout. The
// layout goes into a temporary folder next to out first, so that out gets
// only a complete layout. The entry of the image in index.json gets the
// annotations of name.
func writeKitLayout(ctx context.Context, archive, out string, name kitLayoutName) (string, error) {
	if err := checkLayoutOut(out); err != nil {
		return "", &cmdError{msg: err.Error()}
	}
	parent := filepath.Dir(out)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", &cmdError{msg: fmt.Sprintf("cannot make the folder %s: %s", parent, pathErrText(err))}
	}
	tmp, err := os.MkdirTemp(parent, ".sandpit-layout-")
	if err != nil {
		return "", &cmdError{msg: fmt.Sprintf("cannot make a folder in %s: %s", parent, pathErrText(err))}
	}
	done := false
	defer func() {
		if !done {
			os.RemoveAll(tmp)
		}
	}()
	f, err := os.Open(archive)
	if err != nil {
		return "", err
	}
	defer f.Close()
	d, err := layoutstage.StageTar(ctx, tmp, f, layoutstage.Options{})
	if err != nil {
		return "", &sandpitError{msg: fmt.Sprintf("the kit of the builder is not a valid OCI layout: %s", oneLine(err.Error())),
			hint: "Look at the build output above, and build again."}
	}
	if err := nameKitLayout(tmp, name); err != nil {
		return "", &sandpitError{msg: fmt.Sprintf("cannot name the kit in the OCI layout: %s", oneLine(err.Error())),
			hint: "Look at the build output above, and build again."}
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return "", err
	}
	// out is missing or an empty folder (checkLayoutOut).
	if err := os.Remove(out); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", &cmdError{msg: fmt.Sprintf("cannot use the layout folder %s: %s", out, pathErrText(err))}
	}
	if err := os.Rename(tmp, out); err != nil {
		return "", &cmdError{msg: fmt.Sprintf("cannot write the layout folder %s: %s", out, pathErrText(err))}
	}
	done = true
	return d, nil
}

// nameKitLayout adds the annotations of name to the entry of the image in
// index.json of the staged layout in the folder dir. layoutstage checked
// the layout, so index.json has exactly one entry.
func nameKitLayout(dir string, name kitLayoutName) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.Open(layoutstage.IndexFile)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(f, layoutstage.MaxIndex+1))
	f.Close()
	if err != nil {
		return err
	}
	if len(raw) > layoutstage.MaxIndex {
		return fmt.Errorf("%s has more than %d bytes", layoutstage.IndexFile, layoutstage.MaxIndex)
	}
	out, err := setKitLayoutName(raw, name)
	if err != nil {
		return err
	}
	return root.WriteFile(layoutstage.IndexFile, out, 0o600)
}

// setKitLayoutName returns the index.json raw with the annotations of name
// on its only entry. The other fields of the file and of the entry do not
// change. Earlier values of the two annotations are replaced.
func setKitLayoutName(raw []byte, name kitLayoutName) ([]byte, error) {
	var idx map[string]json.RawMessage
	if err := json.Unmarshal(raw, &idx); err != nil || idx == nil {
		return nil, fmt.Errorf("%s is not a JSON object", layoutstage.IndexFile)
	}
	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(idx["manifests"], &entries); err != nil || len(entries) != 1 || entries[0] == nil {
		return nil, fmt.Errorf("%s does not have exactly one image", layoutstage.IndexFile)
	}
	var ann map[string]string
	if a, ok := entries[0]["annotations"]; ok {
		if err := json.Unmarshal(a, &ann); err != nil {
			return nil, fmt.Errorf("the annotations of the image in %s are not valid", layoutstage.IndexFile)
		}
	}
	if ann == nil {
		ann = map[string]string{}
	}
	ann[annotationRefName] = name.refName
	ann[annotationImageName] = name.imageName
	var err error
	if entries[0]["annotations"], err = json.Marshal(ann); err != nil {
		return nil, err
	}
	if idx["manifests"], err = json.Marshal(entries); err != nil {
		return nil, err
	}
	return json.Marshal(idx)
}

// folderKit builds the kit folder or the Git source of a --kit value, and returns the
// value for the daemon: the reference of the kit, and the arguments that
// are not build arguments. The build arguments of the folder go to the
// build.
func (a *app) folderKit(cmd *cobra.Command, k api.KitRefArgs) (api.KitRefArgs, error) {
	from, err := a.openKitFolder(cmd.Context(), k.Ref)
	if err != nil {
		return k, err
	}
	defer from.clean()
	o := kitBuildOpts{dir: from.dir, commit: from.commit, cache: from.cache, args: map[string]string{}}
	src, err := kits.OpenFolder(from.dir)
	if err != nil {
		return k, &cmdError{msg: err.Error(), hint: "Give a kit folder with a kit descriptor, or a kit reference."}
	}
	rest := map[string]string{}
	if k.Args != nil {
		for name, v := range *k.Args {
			if src.IsBuildArg(name) {
				if err := checkKitBuildArg(name, v); err != nil {
					return k, usagef(cmd, "bad argument of the kit %s: %v", k.Ref, err)
				}
				o.args[name] = v
				continue
			}
			if a, ok := src.Descriptor.Args[name]; ok && a.BuildSecret != "" {
				return k, usagef(cmd, "the argument %s of the kit %s is a build secret, and Sandpit does not support build secrets", name, k.Ref)
			}
			rest[name] = v
		}
	}
	o.setKeepCmd(k.Ref)
	res, err := a.buildKit(cmd, o)
	if err != nil {
		return k, err
	}
	out := api.KitRefArgs{Ref: res.ref}
	if len(rest) > 0 {
		out.Args = &rest
	}
	return out, nil
}

// isFolderKit tells if a --kit reference is a kit folder on this computer:
// it starts with ".", "/" or "~/", or it is an absolute path.
func isFolderKit(ref string) bool {
	if strings.HasPrefix(ref, "~/") || ref == "~" {
		return true
	}
	r, err := kits.ParseRef(ref)
	return err == nil && r.Kind == kits.RefDir
}
