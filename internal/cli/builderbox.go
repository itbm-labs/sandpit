package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// A builderBox is the builder sandbox of one build. The CLI has a lease on
// it and renews the lease during the build, so that the daemon ends the build
// when the CLI goes away in any way: Ctrl-C, a closed terminal, SIGKILL or a
// lost connection to a remote host.
//
// With a cache key, the daemon keeps the builder after the build, and the
// next build of the same project with the same base template gets it, with
// the build cache of its Docker Engine. See the section Builder sandboxes of
// the package sandbox.

const (
	// builderLease is the lease time of a builder sandbox. A stopped CLI,
	// for example after Ctrl-Z, loses its builder after this time.
	builderLease = 60 * time.Second
	// builderRenew is the time between two renewals.
	builderRenew = builderLease / 4
	// builderCallTimeout limits each call about the lease.
	builderCallTimeout = 10 * time.Second
	// builderEndTimeout limits the work at the end of a build.
	builderEndTimeout = 2 * time.Minute
)

// The first parts of the keys of the build caches (projectCache). Each
// storage driver has its own one.
const (
	// cacheDocker is for template build and kit build.
	cacheDocker = "docker"
	// cacheDockerNative is for the kit sets (kitSetStorage).
	cacheDockerNative = "docker-native"
)

// projectCache returns the key of the build cache for the builds of the
// project in the host folder dir. extra names other host files that the
// build reads.
//
// The builders with the same key share all their Docker data: the layers,
// and the cache mounts of RUN steps, whose content no key of BuildKit
// covers. An agent in direct mode can change the Dockerfile of its
// workspace. So each project has its own builder, and a build cannot change
// the files that a build of another project uses.
func projectCache(kind, dir string, extra ...string) string {
	h := sha256.New()
	for _, p := range append([]string{dir}, extra...) {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return kind + "-" + hex.EncodeToString(h.Sum(nil)[:8])
}

// reasonBuilderLost is the reason of the error of a create that got a kept
// builder sandbox that does not start. The daemon removed it.
const reasonBuilderLost = "builder_lost"

// builderInputs are the guest paths with the inputs and the output of a
// build. A kept builder sandbox must not give them to the next build.
var builderInputs = []string{"/work", "/tmp/sandpit-build", builderImage}

// builderTidyScript makes the build cache not larger than the number of
// bytes in the first argument, and removes the paths in the other ones. A
// Buildx of an earlier version has the flag --keep-storage.
const builderTidyScript = `max="$1"; shift
rm -rf "$@"
docker buildx prune -f --max-used-space "$max" >/dev/null 2>&1 ||
  docker buildx prune -f --keep-storage "$max" >/dev/null 2>&1`

// errLeaseLost ends a build whose builder sandbox belongs to it no more.
var errLeaseLost = &sandpitError{
	msg: fmt.Sprintf("the daemon ended the build, because the CLI did not renew its lease for %d seconds", int(builderLease/time.Second)),
	hint: "This occurs when the CLI stops (Ctrl-Z), when the computer sleeps, when the daemon does not answer, " +
		"or when the builder sandbox is removed during the build. Run the command again.",
}

type builderBox struct {
	a *app
	c *client.Client
	j *buildJob
	// ctx is the context of the build. It ends with the cause errLeaseLost
	// when the lease ends.
	ctx    context.Context
	cancel context.CancelCauseFunc
	// name is the name of the sandbox, or its ID before the create ends.
	// Empty means that there is no builder sandbox.
	name string
	sb   *api.Sandbox
	// lease is the ID of the lease, or "" for a daemon of an earlier
	// version, which has no leases.
	lease string
	// stop ends the renewals and waits for the end of the last one.
	stop func()
	// since is the start of the build on the clock of the daemon.
	since time.Time
	// built tells that the build command succeeded.
	built bool
}

func (a *app) newBuilderBox(ctx context.Context, c *client.Client, j *buildJob) *builderBox {
	b := &builderBox{a: a, c: c, j: j, stop: func() {}}
	b.ctx, b.cancel = context.WithCancelCause(ctx)
	return b
}

// open makes the builder sandbox, or gets the kept one, and waits until it
// runs. Always call end, also after an error.
func (b *builderBox) open() error {
	err := b.create()
	var ae *client.Error
	if errors.As(err, &ae) && ae.Reason == reasonBuilderLost {
		// The daemon removed the kept builder sandbox. The next request
		// makes a new one.
		b.stop()
		b.name = ""
		b.a.infof("The builder sandbox with the build cache does not start. Making a new one...")
		err = b.create()
	}
	return err
}

func (b *builderBox) create() error {
	a, base := b.a, b.j.base
	b.lease = randomHex(16)
	req := api.SandboxCreate{Agent: "shell", Template: &base, Builder: &api.BuilderCreate{
		LeaseId: b.lease, LeaseSeconds: int(builderLease / time.Second), LocalImages: &b.j.localImages}}
	if b.j.cache != "" {
		req.Builder.Cache = &b.j.cache
	}
	a.infof("Making the builder sandbox from %s...", clean(base))
	op, err := b.c.CreateSandbox(b.ctx, req)
	if client.UnknownField(err) == "builder" {
		return b.createOld()
	}
	if err != nil {
		return err
	}
	b.name, b.since = str(op.Target), op.CreatedAt
	b.renew()
	return b.wait(op)
}

// createOld makes the builder sandbox on a daemon of an earlier version. It
// has no lease and no build cache, and the CLI removes it at the end.
func (b *builderBox) createOld() error {
	b.lease = ""
	name := "sandpit-build-" + randomHex(3)
	// A RUN step has no placeholder, but the gateway adds a secret also to
	// a request with no placeholder. A build must not use the secrets of
	// the user in this way, so the builder sandbox gets no credentials.
	req := api.SandboxCreate{Agent: "shell", Name: &name, Mode: ptr(api.Mountless), Template: &b.j.base, Start: ptr(true), Credentials: ptr(false)}
	op, err := b.c.CreateSandbox(b.ctx, req)
	if client.UnknownField(err) == "credentials" {
		// A daemon of a still earlier version. Its builds run with the
		// credentials, as before.
		req.Credentials = nil
		op, err = b.c.CreateSandbox(b.ctx, req)
	}
	if err != nil {
		return err
	}
	b.name, b.since = name, op.CreatedAt
	return b.wait(op)
}

// wait waits for the end of the create operation op.
func (b *builderBox) wait(op *api.Operation) error {
	op, err := b.a.waitOp(b.ctx, b.c, op.Id, "builder")
	if err != nil {
		return err
	}
	if op.Sandbox == nil {
		return nil
	}
	b.sb = op.Sandbox
	if b.sb.Name != "" {
		b.name = b.sb.Name
	}
	if b.cached() {
		// The last build can have left its inputs: its CLI had no time to
		// remove them.
		if err := b.a.prepareBuilder(b.ctx, b.c, b.name, append([]string{"rm", "-rf"}, builderInputs...)...); err != nil {
			return err
		}
	}
	return nil
}

// cached tells if the daemon keeps the builder sandbox after the build.
func (b *builderBox) cached() bool {
	return b.lease != "" && b.sb != nil && b.sb.Builder != nil && str(b.sb.Builder.Cache) != ""
}

// prepareBuilder runs a short command in the builder sandbox before the
// build. Its exit code is not the result of the build, so an error has a
// message.
func (a *app) prepareBuilder(ctx context.Context, c *client.Client, name string, cmdline ...string) error {
	err := a.runBuilder(ctx, c, name, cmdline, false)
	var ex *exitError
	if errors.As(err, &ex) {
		return &sandpitError{msg: fmt.Sprintf("cannot prepare the builder sandbox %s: %s failed with exit code %d", clean(name), cmdline[0], ex.code),
			hint: "Run the command again. When it fails again, remove the build cache: sandpit template cache prune"}
	}
	if err != nil {
		return fmt.Errorf("prepare the builder: %w", err)
	}
	return nil
}

// renew renews the lease until the call of b.stop. When the daemon answers
// that the lease ended, it ends the build.
func (b *builderBox) renew() {
	ctx, cancel := context.WithCancel(context.WithoutCancel(b.ctx))
	done := make(chan struct{})
	id, lease := b.name, b.lease
	every := b.a.renewEvery
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			rctx, rcancel := context.WithTimeout(ctx, builderCallTimeout)
			err := b.c.RenewLease(rctx, id, lease)
			rcancel()
			// Another error can be a daemon that restarts: the lease goes
			// on then, so the next renewal can still be in time.
			if client.IsConflict(err) || client.IsNotFound(err) {
				b.cancel(errLeaseLost)
				return
			}
		}
	}()
	b.stop = func() {
		cancel()
		<-done
	}
}

// end ends the use of the builder sandbox. err is the error of the build. It
// returns the error for the user.
func (b *builderBox) end(err error) error {
	defer b.cancel(nil)
	if b.name == "" {
		b.stop()
		return err
	}
	gone := false
	if b.lease == "" {
		gone = b.endOld()
	} else {
		lost := errors.Is(context.Cause(b.ctx), errLeaseLost)
		if !lost {
			gone = b.release()
		}
		b.stop()
		if lost && err != nil {
			return errLeaseLost
		}
	}
	if gone && err != nil {
		return b.j.goneBuilderError(err, b.name)
	}
	return err
}

// release gives the builder sandbox back to the daemon. The CLI does not
// wait until it stops. The context of the build can have ended. release
// returns true when the user cannot use the sandbox any more.
func (b *builderBox) release() (gone bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), builderEndTimeout)
	defer cancel()
	if b.built && b.cached() && !b.j.keep && b.ctx.Err() == nil {
		// The Docker data has the content of the layers and the files of
		// the layers. The build cache counts only the files, so it gets
		// less than the limit. The daemon removes a builder sandbox that is
		// still larger than the limit.
		limit := int64(0)
		if l := b.sb.Builder.CacheLimitBytes; l != nil {
			limit = *l / 10 * 6
		}
		if limit > 0 {
			tidy := append([]string{"sh", "-c", builderTidyScript, "sh", strconv.FormatInt(limit, 10)}, builderInputs...)
			_ = b.a.runBuilder(ctx, b.c, b.name, tidy, false)
		}
	}
	_, err := b.c.ReleaseBuilder(ctx, b.name, b.lease, b.j.keep)
	switch {
	case client.IsConflict(err) || client.IsNotFound(err):
		// The lease ended, or the create failed: the daemon has removed the
		// builder sandbox.
		return true
	case err != nil:
		b.a.warnf("cannot end the builder sandbox %s: %s. The daemon ends it after %d seconds.", clean(b.name), oneLine(apiMessage(err)), int(builderLease/time.Second))
	case b.j.keep:
		b.a.infof("The builder sandbox %s stays. Remove it with: sandpit rm -f %s", clean(b.name), clean(b.name))
	default:
		return true
	}
	return false
}

// endOld removes the builder sandbox on a daemon of an earlier version. It
// returns true when the sandbox is gone.
func (b *builderBox) endOld() (gone bool) {
	if b.j.keep {
		b.a.infof("The builder sandbox %s stays. Remove it with: sandpit rm -f %s", clean(b.name), clean(b.name))
		return false
	}
	// The removal takes some seconds, also after a signal.
	b.a.infof("Removing the builder sandbox %s...", clean(b.name))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), builderEndTimeout)
	defer cancel()
	return b.remove(ctx)
}

// remove removes the builder sandbox and waits for the end. It returns true
// when the sandbox is gone.
func (b *builderBox) remove(ctx context.Context) (gone bool) {
	op, err := b.c.RemoveSandbox(ctx, b.name, true)
	if err == nil {
		_, err = b.c.Wait(ctx, op.Id)
	}
	if err != nil && !client.IsNotFound(err) {
		b.a.warnf("cannot remove the builder sandbox %s: %s. Remove it with: sandpit rm -f %s", clean(b.name), oneLine(apiMessage(err)), clean(b.name))
		return false
	}
	return true
}

const (
	// maxBlockedRecords limits the records of the policy log that
	// blockedHint reads, and maxBlockedHosts the hosts that it names.
	maxBlockedRecords = 1000
	maxBlockedHosts   = 10
)

// plainHost is the form of a host name or an IPv4 address that the user can
// copy into a command. The guest gives the host of a record, so a host with
// another form never goes into a command.
var plainHost = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_.-]{0,251}[A-Za-z0-9_])?$`)

// blockedHint names the hosts that the network policy blocked during the
// build, and the command that allows them. It returns "" when there is no
// such host, or when the daemon does not give the records.
func (b *builderBox) blockedHint() string {
	if b.name == "" || b.sb == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(b.ctx), builderCallTimeout)
	defer cancel()
	recs, err := b.c.PolicyLog(ctx, &api.GetPolicyLogParams{Sandbox: &b.name, Decision: ptr(api.GetPolicyLogParamsDecisionDeny),
		Since: &b.since, Limit: ptr(maxBlockedRecords)})
	if err != nil {
		return ""
	}
	return blockedHostsText(recs)
}

// blockedHostsText is the text of blockedHint for the records recs.
func blockedHostsText(recs []api.NetworkRecord) string {
	// Only a new rule can change these decisions. Another rule, for example
	// a deny rule of the user or a rule of the organisation, needs a look.
	allowable := []string{policy.RulePresetDefault, policy.RuleApprovalDenied}
	var allow, other []string
	for _, r := range recs {
		if r.Decision != api.NetworkRecordDecisionDeny || r.Host == "" || r.Kind != nil && *r.Kind != "" && *r.Kind != "network" {
			continue
		}
		host := r.Host
		if r.Port != 443 && r.Port != 80 {
			host = net.JoinHostPort(r.Host, strconv.Itoa(r.Port))
		}
		if slices.Contains(allowable, r.RuleId) && plainHost.MatchString(r.Host) {
			if !slices.Contains(allow, host) {
				allow = append(allow, host)
			}
			continue
		}
		host = fmt.Sprintf("%s (rule %s)", oneLine(clip(host, 260)), oneLine(clip(r.RuleId, 128)))
		if !slices.Contains(other, host) {
			other = append(other, host)
		}
	}
	var out []string
	if len(other) > 0 {
		out = append(out, fmt.Sprintf("The policy blocked %s. To see the records, run: sandpit policy log --decision deny.", listHosts(other, ", ")))
	}
	if len(allow) > 0 {
		it := "it"
		if len(allow) > 1 {
			it = "them"
		}
		out = append(out, fmt.Sprintf("The policy blocked %s. Allow %s with: sandpit policy allow network %s", listHosts(allow, ", "), it, listHosts(allow, " ")))
	}
	return strings.Join(out, " ")
}

// listHosts joins the first maxBlockedHosts hosts of list.
func listHosts(list []string, sep string) string {
	return strings.Join(list[:min(len(list), maxBlockedHosts)], sep)
}

// cancelSignals are the signals that end a command that cleans up: Ctrl-C,
// SIGTERM, and SIGHUP of a terminal that closes. A CLI under nohup ignores
// SIGHUP, and a call of Notify would undo that.
func (a *app) cancelSignals() []os.Signal {
	sigs := []os.Signal{os.Interrupt, sigTerm}
	if sigHup != nil && !a.d.Ignored(sigHup) {
		sigs = append(sigs, sigHup)
	}
	return sigs
}
