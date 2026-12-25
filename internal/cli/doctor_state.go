package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// maxRepairChecks limits the sandboxes that doctor names.
const maxRepairChecks = 20

// checkRepairs tells about the sandboxes that cannot start before a repair:
// an operation on them did not end, or the daemon cannot read their state
// file. It gives no line when each sandbox is complete.
func checkRepairs(ctx context.Context, c *client.Client) []check {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	list, err := c.ListSandboxes(ctx, nil)
	if err != nil {
		return []check{{Name: "sandboxes", Status: checkWarn, Message: "cannot read the list of the sandboxes: " + clean(err.Error())}}
	}
	var out []check
	more := 0
	for _, sb := range list {
		if sb.Repair == nil {
			continue
		}
		if len(out) == maxRepairChecks {
			more++
			continue
		}
		name := clean(sb.Name)
		if sb.Id != sb.Name {
			name += " (" + clean(sb.Id) + ")"
		}
		out = append(out, check{ID: "sandboxes", Name: "sandbox " + name, Status: checkWarn, Message: str(sb.Error), Hint: repairHint(&sb)})
	}
	if more > 0 {
		out = append(out, check{Name: "sandboxes", Status: checkWarn, Message: fmt.Sprintf("the number of other sandboxes that need a repair is %d", more),
			Hint: "Show the sandboxes: sandpit ls"})
	}
	return out
}

// repairHint tells how to repair a sandbox.
func repairHint(sb *api.Sandbox) string {
	name := clean(sb.Name)
	switch *sb.Repair {
	case api.SandboxRepairCreate:
		return "Run the command that made the sandbox again. Or remove it: sandpit rm " + name
	case api.SandboxRepairRecreate:
		return "Run the recreate again: sandpit recreate " + name
	case api.SandboxRepairStateFile:
		return "Update Sandpit when a newer version wrote the file. Else remove the sandbox: sandpit rm -f " + clean(sb.Id)
	}
	return "Remove the sandbox: sandpit rm -f " + name
}

// checkNetworkLog tells about records that the network log lost. It gives
// no line when no record is lost, or when an older daemon does not tell.
func checkNetworkLog(info *api.SystemInfo) []check {
	l := info.NetworkLog
	if l == nil || l.Lost <= 0 {
		return nil
	}
	c := check{Name: "network log", Status: checkWarn,
		Message: fmt.Sprintf("the daemon could not write %s of the policy log since it started; the last error is: %s",
			plural(int(l.Lost), "record"), str(l.Error))}
	file := "the log file"
	if p := info.Paths["audit_log"]; p != "" {
		file = p
	}
	if l.Failing {
		c.Hint = "Records are lost until the daemon can write to " + file + ". Free some disk space, and check the folder of the file."
	} else {
		c.Hint = "The daemon can write to " + file + " again, but the lost records do not come back. The daemon log tells the time: sandpit daemon logs"
	}
	return []check{c}
}
