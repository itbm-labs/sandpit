package cli

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The summary of the blocked hosts at the end of run and attach. A user who
// works in an agent session sees only the error of the program, for example a
// failed download. The summary tells that Sandpit blocked it, and what to do.

const (
	// blockSummaryTimeout is the longest time of one call for the summary.
	blockSummaryTimeout = 3 * time.Second
	// maxBlockLines is the largest number of hosts in the summary.
	maxBlockLines = 5
)

// blockWatch finds the connections that the policy blocked during an attach.
type blockWatch struct {
	a       *app
	c       *client.Client
	sandbox string
	// since is the start of the attach on the clock of the daemon. Zero
	// means the first record.
	since time.Time
	off   bool
}

// watchBlocks starts the watch of the sandbox, before the attach. When this
// command started the sandbox, the watch also has the blocks of the start,
// for example of the install commands of a kit.
func (a *app) watchBlocks(ctx context.Context, c *client.Client, sb *api.Sandbox) *blockWatch {
	w := &blockWatch{a: a, c: c, sandbox: sb.Name, off: a.quiet || a.jsonOut(), since: a.started}
	switch {
	case w.off || !w.since.IsZero():
		return w
	case !a.remote():
		w.since = time.Now()
		return w
	}
	// The clock of the server can be different. Its newest record gives a
	// time before the attach.
	ctx, cancel := context.WithTimeout(ctx, blockSummaryTimeout)
	defer cancel()
	last, err := c.PolicyLog(ctx, &api.GetPolicyLogParams{Sandbox: &w.sandbox, Limit: ptr(1)})
	switch {
	case err != nil:
		w.off = true
	case len(last) > 0:
		w.since = last[len(last)-1].Time.Add(time.Nanosecond)
	}
	return w
}

// report prints the summary after the attach. It is only a help for the
// user, so an error gives no message.
func (w *blockWatch) report() {
	if w.off {
		return
	}
	// The context of the command can be at its end.
	ctx, cancel := context.WithTimeout(context.Background(), blockSummaryTimeout)
	defer cancel()
	deny := api.GetPolicyLogParamsDecisionDeny
	params := &api.GetPolicyLogParams{Sandbox: &w.sandbox, Decision: &deny, Limit: ptr(maxLogRecords)}
	if !w.since.IsZero() {
		params.Since = &w.since
	}
	records, err := w.c.PolicyLog(ctx, params)
	if err != nil {
		return
	}
	w.a.printBlocks(w.sandbox, blockedDests(records))
}

// blockedDest is a destination that the policy blocked.
type blockedDest struct {
	name  string
	count int
	rec   api.NetworkRecord
	// others tells that this is not one host: the log has only the number of
	// these blocks (see audit.ManyHosts).
	others bool
}

// blockedDests returns the destinations of the denied records that the user
// does not know about, the ones with the most records first. It leaves out
// the blocks of a deny rule of the user and the answers of the user to
// approvals. So a deny rule for a host also stops its line in the summary.
func blockedDests(records []api.NetworkRecord) []blockedDest {
	var out []blockedDest
	index := map[string]int{}
	named := map[string]bool{}
	for _, r := range records {
		if tellBlock(r) && r.PathType != api.PathTypeDns {
			named[strings.ToLower(recordHost(r))] = true
		}
	}
	var many *blockedDest
	for _, g := range groupRecords(records) {
		r := g.rec
		host := strings.ToLower(recordHost(r))
		dns := r.PathType == api.PathTypeDns
		if host == audit.ManyHosts && tellBlock(r) {
			// One line at the end is for all hosts that the log does not
			// name.
			if many == nil {
				many = &blockedDest{name: "other hosts", others: true, rec: r}
			}
			many.count += g.Count
			continue
		}
		if host == "" || !tellBlock(r) || dns && named[host] {
			// The connection to the host says more than its DNS query.
			continue
		}
		name := host
		if !dns && r.Port != 0 {
			name = net.JoinHostPort(host, strconv.Itoa(r.Port))
		}
		if i, ok := index[name]; ok {
			out[i].count += g.Count
			continue
		}
		index[name] = len(out)
		out = append(out, blockedDest{name: name, count: g.Count, rec: r})
	}
	if many != nil {
		out = append(out, *many)
	}
	return out
}

// tellBlock tells if the summary has the record.
func tellBlock(r api.NetworkRecord) bool {
	if r.Decision != api.NetworkRecordDecisionDeny || str(r.Kind) != "" && str(r.Kind) != "network" {
		return false
	}
	switch r.PathType {
	case api.PathTypeUdp, api.PathTypeIcmp, api.PathTypeMcp:
		return false
	}
	id := r.RuleId
	if id == policy.RuleApprovalDenied {
		return false
	}
	for _, p := range []string{"preset:", "builtin:", "kit:", "approval:", "org:", "org-", policy.RuleHookPrefix} {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}

// printBlocks writes the summary to stderr. The hosts come from the guest.
func (a *app) printBlocks(sandbox string, list []blockedDest) {
	if len(list) == 0 {
		return
	}
	hosts := plural(len(list), "host")
	if n := len(list) - 1; list[n].others {
		hosts = "many hosts"
		if n > 0 {
			hosts = "more than " + plural(n, "host")
		}
	}
	a.infof("Sandpit blocked %s in this session:", hosts)
	for i, d := range list {
		if i == maxBlockLines {
			a.infof("  and %d more. See them with: %s", len(list)-i, a.sandpitCmd("policy log --summary --decision deny --sandbox "+shellquote.Word(sandbox)))
			break
		}
		h := a.allowHint(d.rec)
		line := fmt.Sprintf("  %s (%s).", oneLine(cutText(d.name, maxTableURL)), plural(d.count, "time"))
		if h.isCommand {
			line += " To allow it, run: " + h.text
		} else {
			line += " " + h.text
		}
		a.infof("%s", line)
		if h.group != "" {
			a.infof("    Or allow all hosts of the group %s: %s", h.groupName, h.group)
		}
	}
}
