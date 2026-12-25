package cli

import (
	"fmt"

	"github.com/itbm-labs/sandpit/pkg/api"
)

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
