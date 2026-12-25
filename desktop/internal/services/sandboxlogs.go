package services

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the log lines that the app shows.
const (
	// maxSandboxLogLines is the most lines of each source of
	// SandboxService.Logs.
	maxSandboxLogLines = 5000
	// maxSandboxLogBytes is the most text of one answer. The app then has
	// only the last lines.
	maxSandboxLogBytes = 4 << 20
	// maxSandboxLogLine is the longest line in bytes.
	maxSandboxLogLine = 4 << 10
)

// SandboxLogs are the last lines of the logs of a sandbox. The messages are
// untrusted data of the sandbox: show them only as text.
type SandboxLogs struct {
	Lines []api.SandboxLogEntry `json:"lines"`
	// Cut tells that there are earlier lines that the app left out.
	Cut bool `json:"cut"`
}

func checkLogSource(source string) (api.SandboxLogSource, error) {
	switch s := api.SandboxLogSource(source); s {
	case "", api.LogSourceAgent, api.LogSourceHelper:
		return s, nil
	}
	return "", invalidf("the source must be agent, helper or empty")
}

// Logs returns the last lines of the output of the agent and of the log of
// the helper process, sorted by time, as "sandpit logs" does. source is
// "agent" or "helper", or "" for both. The daemon keeps the logs after a
// stop.
//
// To follow the logs, call Logs again: its last lines are the ones that are
// on the terminal of the agent now, and a stream does not have them.
func (s *SandboxService) Logs(ctx context.Context, id, source string, tail int) (*SandboxLogs, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	src, err := checkLogSource(source)
	if err != nil {
		return nil, err
	}
	if tail < 1 || tail > maxSandboxLogLines {
		return nil, invalidf("the number of lines must be from 1 to %d", maxSandboxLogLines)
	}
	out := &SandboxLogs{Lines: []api.SandboxLogEntry{}}
	size := 0
	count := map[api.SandboxLogSource]int{}
	// One more line of each source tells if there are earlier lines.
	more := tail + 1
	err = s.d.Client.SandboxLogs(ctx, id, client.LogOptions{Source: src, Tail: &more}, func(e api.SandboxLogEntry) error {
		e.Source = api.SandboxLogSource(cleanText(string(e.Source), 32))
		e.Message = cleanText(e.Message, maxSandboxLogLine)
		out.Lines = append(out.Lines, e)
		count[e.Source]++
		size += len(e.Message)
		for size > maxSandboxLogBytes {
			size -= len(out.Lines[0].Message)
			count[out.Lines[0].Source]--
			out.Lines = out.Lines[1:]
			out.Cut = true
		}
		return nil
	})
	if err != nil {
		return nil, logsError(err)
	}
	keep := out.Lines[:0:0]
	for _, e := range out.Lines {
		if count[e.Source] > tail {
			count[e.Source]--
			out.Cut = true
			continue
		}
		keep = append(keep, e)
	}
	if out.Lines = keep; keep == nil {
		out.Lines = []api.SandboxLogEntry{}
	}
	return out, nil
}

// SaveLogs writes all lines of the logs of a sandbox to a file that the user
// selects in a native dialog, and returns the path of the file. It returns
// "" when the user cancels. Only the user can read the file, because the
// output of an agent can have secrets.
func (s *SandboxService) SaveLogs(ctx context.Context, id, source string) (string, error) {
	if err := checkID("sandbox", id); err != nil {
		return "", err
	}
	src, err := checkLogSource(source)
	if err != nil {
		return "", err
	}
	sb, err := s.d.Client.GetSandbox(ctx, id)
	if err != nil {
		return "", err
	}
	return s.d.saveFile(ctx, "Save the logs", fileName(sb.Name, "sandbox")+".log", func(w io.Writer) error {
		bw := bufio.NewWriter(w)
		err := s.d.Client.SandboxLogs(ctx, sb.Id, client.LogOptions{Source: src}, func(e api.SandboxLogEntry) error {
			at := "-"
			if e.Time != nil {
				at = e.Time.Local().Format(time.RFC3339)
			}
			_, err := fmt.Fprintf(bw, "%s [%s] %s\n", at, cleanText(string(e.Source), 32), cleanText(e.Message, 1<<20))
			return err
		})
		if err != nil {
			return logsError(err)
		}
		return bw.Flush()
	})
}

// fileName returns a name for a file from a text of the daemon: only
// letters, digits, "-", "_" and ".". It returns fallback for a text with
// nothing to keep.
func fileName(s, fallback string) string {
	var b []byte
	for i := 0; i < len(s) && len(b) < 100; i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.' && len(b) > 0:
			b = append(b, c)
		}
	}
	if len(b) == 0 {
		return fallback
	}
	return string(b)
}

// logsError explains the error of a daemon that has no logs of a sandbox.
func logsError(err error) error {
	if client.IsUnknownCall(err) {
		return &Error{Code: client.CodeNotImplemented, Message: "this version of the daemon keeps no logs of the sandboxes", Hint: "Update the daemon, and start it again."}
	}
	return err
}
