package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

const (
	// statsFirst is the time between the two measurements of the first
	// table: the use of CPU is the difference of two values.
	statsFirst = time.Second
	// statsInterval is the time between two tables.
	statsInterval = 2 * time.Second
)

// sandboxStats is the use of resources of one sandbox, as sandpit stats
// --json prints it. A value that the daemon cannot measure is not there.
type sandboxStats struct {
	Name  string           `json:"name"`
	ID    string           `json:"id"`
	State api.SandboxState `json:"state"`
	Time  time.Time        `json:"time"`
	// CPUPercent is the use of CPU in percent of all CPUs of the sandbox.
	CPUPercent           *float64 `json:"cpu_percent,omitempty"`
	CPUs                 *int     `json:"cpus,omitempty"`
	MemoryUsageBytes     *int64   `json:"memory_usage_bytes,omitempty"`
	MemoryLimitBytes     *int64   `json:"memory_limit_bytes,omitempty"`
	DiskUsageBytes       *int64   `json:"disk_usage_bytes,omitempty"`
	DiskLimitBytes       *int64   `json:"disk_limit_bytes,omitempty"`
	NetworkReceivedBytes *int64   `json:"network_received_bytes,omitempty"`
	NetworkSentBytes     *int64   `json:"network_sent_bytes,omitempty"`
}

func (a *app) statsCmd() *cobra.Command {
	var noStream bool
	cmd := &cobra.Command{
		Use:   "stats [NAME...]",
		Short: "Show the CPU, memory, disk and network use of sandboxes",
		Long: `Stats shows the resources that sandboxes use now, and measures them again each
2 seconds until you stop it with Ctrl+C. With no NAME, it shows all sandboxes
that run. --no-stream shows one table and ends.

  CPU       the use of CPU, in percent of all CPUs of the sandbox. 100% means
            that the sandbox uses all its CPUs.
  MEMORY    the memory that the sandbox uses on the host, and its limit
  DISK      the size of the disk of the sandbox on the host, and its limit
  NET IN    the bytes that the sandbox received through the gateway since the
            start of the sandbox or of the daemon
  NET OUT   the bytes that the sandbox sent

A - is a value that the daemon cannot measure, for example of a sandbox that
does not run. With --format json, each table is one JSON array.`,
		Example: `  sandpit stats
  sandpit stats claude-my-app --no-stream
  sandpit stats --no-stream --json`,
		ValidArgsFunction: a.completeSandboxes,
		Args:              cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			err = a.showStats(ctx, c, uniqueNames(args), noStream)
			if ctx.Err() != nil && cmd.Context().Err() == nil {
				// Ctrl+C ends the command.
				return nil
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&noStream, "no-stream", false, "show one table and end")
	return cmd
}

// showStats prints the use of the sandboxes names, or of all sandboxes that
// run, until ctx ends. With once it prints one table.
func (a *app) showStats(ctx context.Context, c *client.Client, names []string, once bool) error {
	m := statsMeter{names: names}
	if _, err := m.read(ctx, c); err != nil {
		return err
	}
	redraw := !once && !a.jsonOut() && a.term.StdoutIsTerminal()
	for wait := statsFirst; ; wait = statsInterval {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		list, err := m.read(ctx, c)
		if err != nil {
			return err
		}
		switch {
		case !a.jsonOut():
			var buf bytes.Buffer
			if err := statsTable(&buf, list); err != nil {
				return err
			}
			text := buf.String()
			if redraw {
				text = a.statsFrame(text, wait == statsFirst)
			}
			if _, err := io.WriteString(a.out, text); err != nil {
				return err
			}
		case once:
			return a.printJSON(list)
		default:
			if err := a.printJSONLine(list); err != nil {
				return err
			}
		}
		if once {
			if len(list) == 0 {
				a.infof("No running sandboxes. See all sandboxes with: sandpit ls --all")
			}
			return nil
		}
	}
}

// statsFrame returns table for a terminal, in the place of the table before.
// Only the first frame clears the screen, so that the table does not flicker.
// It cuts the table at the size of the terminal: a longer one would scroll.
func (a *app) statsFrame(table string, first bool) string {
	lines := strings.Split(strings.TrimSuffix(table, "\n"), "\n")
	if cols, rows, err := a.term.Size(); err == nil && cols > 0 && rows > 2 {
		if len(lines) > rows-1 {
			more := len(lines) - (rows - 2)
			lines = append(lines[:rows-2:rows-2], fmt.Sprintf("... and %d more. Give the names of the sandboxes that you want to see.", more))
		}
		for i, l := range lines {
			if r := []rune(l); len(r) > cols {
				lines[i] = string(r[:cols])
			}
		}
	}
	start := "\x1b[H"
	if first {
		start = clearScreen
	}
	// Each line clears the rest of its row, and the end clears the rows
	// below.
	return start + strings.Join(lines, "\x1b[K\n") + "\x1b[K\n\x1b[J"
}

func statsTable(w io.Writer, list []sandboxStats) error {
	t := newTable(w, "NAME", "STATE", "CPU", "MEMORY", "DISK", "NET IN", "NET OUT")
	for _, s := range list {
		cpu := "-"
		if s.CPUPercent != nil {
			cpu = fmt.Sprintf("%.1f%%", *s.CPUPercent)
			if s.CPUs != nil {
				cpu += " of " + plural(*s.CPUs, "CPU")
			}
		}
		t.row(s.Name, string(s.State), cpu, usedOf(s.MemoryUsageBytes, s.MemoryLimitBytes),
			usedOf(s.DiskUsageBytes, s.DiskLimitBytes), usedOf(s.NetworkReceivedBytes, nil), usedOf(s.NetworkSentBytes, nil))
	}
	return t.flush()
}

// usedOf returns a number of bytes and its limit, for example "1.2 GiB / 8.0
// GiB". Both can be nil.
func usedOf(used, limit *int64) string {
	switch {
	case used == nil:
		return "-"
	case limit == nil || *limit <= 0:
		return humanSize(*used)
	}
	return humanSize(*used) + " / " + humanSize(*limit)
}

// statsMeter reads the use of sandboxes. It keeps the CPU time of the last
// measurement.
type statsMeter struct {
	names []string
	last  map[string]cpuTime
}

type cpuTime struct {
	ns int64
	at time.Time
}

// read measures the sandboxes of m.
func (m *statsMeter) read(ctx context.Context, c *client.Client) ([]sandboxStats, error) {
	all, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Usage: ptr(true)})
	if err != nil {
		return nil, err
	}
	// The daemon measures the sandboxes at the end of the call.
	now := time.Now()
	list := make([]api.Sandbox, 0, len(all))
	for _, name := range m.names {
		i := slices.IndexFunc(all, func(sb api.Sandbox) bool { return sb.Name == name || sb.Id == name })
		if i < 0 {
			return nil, &sandpitError{msg: fmt.Sprintf("no sandbox %q", clean(name)), hint: "List the sandboxes with: sandpit ls --all"}
		}
		list = append(list, all[i])
	}
	if len(m.names) == 0 {
		for _, sb := range all {
			if sb.State == api.SandboxStateRunning {
				list = append(list, sb)
			}
		}
	}
	last := m.last
	m.last = map[string]cpuTime{}
	out := make([]sandboxStats, 0, len(list))
	for _, sb := range list {
		s := sandboxStats{
			Name: sb.Name, ID: sb.Id, State: sb.State, Time: now.UTC(),
			CPUs: sb.Resources.Cpus, MemoryLimitBytes: sb.Resources.MemoryBytes, DiskLimitBytes: sb.Resources.DiskBytes,
			DiskUsageBytes: sb.DiskUsageBytes,
		}
		if sb.State == api.SandboxStateRunning {
			s.MemoryUsageBytes = sb.MemoryUsageBytes
			s.NetworkReceivedBytes, s.NetworkSentBytes = sb.NetworkReceivedBytes, sb.NetworkSentBytes
			if ns := sb.CpuUsageNs; ns != nil {
				m.last[sb.Id] = cpuTime{ns: *ns, at: now}
				if p, ok := last[sb.Id]; ok {
					s.CPUPercent = cpuPercent(p, m.last[sb.Id], val(sb.Resources.Cpus))
				}
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// cpuPercent returns the use of CPU between two measurements, in percent of
// the CPUs of the sandbox. It returns nil when the sandbox started again.
func cpuPercent(from, to cpuTime, cpus int) *float64 {
	d := to.at.Sub(from.at)
	if d <= 0 || to.ns < from.ns {
		return nil
	}
	p := float64(to.ns-from.ns) / float64(d.Nanoseconds()) * 100 / float64(max(cpus, 1))
	// The two measurements are not exactly d apart.
	p = min(p, 100)
	return &p
}
