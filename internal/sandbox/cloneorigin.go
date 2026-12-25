package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The remote origin of a clone. git clone gives the clone the remote
// cloneOrigin (source), which is the host repository. The clone also gets
// origin with the URL of the origin of the host, so that the agent can push a
// branch and open a pull request. The URL has no credentials
// (workspace.PublicRemoteURL): the gateway adds the credentials of the host.

const (
	// cloneOriginExecID starts the IDs of the guest execs that set origin
	// (see cloneProbeExecID).
	cloneOriginExecID = guestproto.QuietExecPrefix + "origin-"
	// cloneOriginTimeout limits the change of the clone.
	cloneOriginTimeout = 2 * time.Minute
)

// cloneOriginScript adds the remote origin to the clone $1. $2 is the
// repository of the host, $3 the URL, $4 the URL for a push or "", $5 the
// default branch of origin or "", and $6 and $7 the branch of HEAD and the
// ref that it follows, or "".
//
// It gets the refs refs/remotes/origin/* of the host, so that origin/main is
// there with no network. The upload-pack of a fetch does not get the options
// of -c, so it gets its own option. A push with no remote goes to origin.
const cloneOriginScript = `read -r _
cd "$1" || exit 1
git config --replace-all remote.origin.url "$3" &&
git config --replace-all remote.origin.fetch '+refs/heads/*:refs/remotes/origin/*' &&
git config remote.pushDefault origin || exit 1
if [ -n "$4" ]; then
  git config --replace-all remote.origin.pushurl "$4" || exit 1
fi
git fetch --quiet --no-tags --upload-pack="git -c safe.directory=$2 upload-pack" "$2" '+refs/remotes/origin/*:refs/remotes/origin/*' || exit 1
git update-ref --no-deref -d refs/remotes/origin/HEAD
if [ -n "$5" ] && git show-ref --verify --quiet "refs/remotes/origin/$5"; then
  git symbolic-ref refs/remotes/origin/HEAD "refs/remotes/origin/$5" || exit 1
fi
if [ -n "$6" ] && git show-ref --verify --quiet "refs/heads/$6"; then
  git config "branch.$6.remote" origin &&
  git config "branch.$6.merge" "$7" || exit 1
fi
exit 0`

// setCloneOrigin adds the remote origin to the new clone of sb. It returns the
// URL, or "" when the host has no origin that the sandbox can use. An origin
// that does not work gives a warning: the clone is good without it. The error
// tells that the sandbox does not run.
func (m *manager) setCloneOrigin(ctx context.Context, rt *runtime, sb *Sandbox) (url, warning string, xerr *Error) {
	c := sb.Clone
	if c.NoOrigin {
		return "", "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, cloneOriginTimeout)
	defer cancel()
	const help = "To add it in the sandbox, run: git remote add origin URL"
	o, err := workspace.HostOrigin(ctx, c.Source)
	if errors.Is(err, workspace.ErrNoOrigin) {
		return "", "", nil
	}
	if err != nil {
		return "", fmt.Sprintf("The clone has no remote origin: %s. %s", cleanText(err.Error(), maxErrText), help), nil
	}
	args := []string{c.Path, cloneSourceDir, o.URL, o.PushURL, o.Head, o.Branch, o.Merge}
	code, msg, xerr := m.guestScript(ctx, rt, sb.Name, cloneOriginExecID+randHex(4), cloneOriginScript, args, io.Discard)
	switch {
	case ctx.Err() != nil:
		return "", "", guestError(sb.Name, ctx.Err())
	case xerr != nil:
		return "", fmt.Sprintf("Sandpit cannot add the remote origin to the clone: %s. %s", xerr.Message, help), nil
	case code != 0:
		return "", fmt.Sprintf("Sandpit cannot add the remote origin to the clone: git failed with exit code %d: %s. %s", code, msg, help), nil
	}
	return o.URL, "", nil
}

// setupClone finishes the new clone of sb in the guest of rt: the remote
// origin, then the host files that git clone does not copy. A second run gives
// the same result, because a daemon can stop between the clone and the end of
// setupClone. The error tells that the sandbox does not run.
func (m *manager) setupClone(ctx context.Context, rt *runtime, sb *Sandbox, progress func(string)) (func(*Sandbox), *Error) {
	url, warning, xerr := m.setCloneOrigin(ctx, rt, sb)
	if xerr != nil {
		return nil, xerr
	}
	progress("looking for files that the clone does not have")
	copied, warnings, xerr := m.copyIntoClone(ctx, rt, sb)
	if xerr != nil {
		return nil, xerr
	}
	if warning != "" {
		warnings = append([]string{warning}, warnings...)
	}
	return func(s *Sandbox) {
		s.Clone.Origin = url
		s.CopiedFiles = copied
		addWarnings(s, warnings)
	}, nil
}
