package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/ocsf"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the command sandpit system events and the helpers that
// write OCSF records. The OCSF records come from the daemon, and they hold
// data from the sandboxes, so the helpers write them only as escaped JSON.

// The action IDs of the OCSF network records.
const (
	ocsfActionAllowed = 1
	ocsfActionDenied  = 2
)

// maxOCSFLine is the largest OCSF record (one line) that the CLI reads.
const maxOCSFLine = 4 << 20

// maxEventType is the longest event type name that --type accepts.
const maxEventType = 64

func (a *app) systemEventsCmd() *cobra.Command {
	var (
		types   []string
		sandbox string
		format  string
	)
	cmd := &cobra.Command{
		Use:   "events",
		Short: "Show the events of the daemon as they occur",
		Long: `Events shows the events of the daemon as they occur, one JSON object on
each line. It waits for new events until you stop it with Ctrl+C. When the
connection breaks, it connects again and continues after the last event.

With --format sandpit (the default), each line is one event of the events
API (GET /v1/events). With --format ocsf, each line is one OCSF ` + ocsf.Version + `
record, for a SIEM (GET /v1/events?format=ocsf). See docs/network-policy.md
for the OCSF mapping.

Use --type to show only some event types. You can give --type more than one
time, or give a list with commas. The event types are:

` + wrapWords(strings.Join(ocsf.EventTypes(), ", ")+".", "  ", 76),
		Example: `  sandpit system events
  sandpit system events --type network.decision --type alert --sandbox claude-my-app
  sandpit system events --format ocsf >> sandpit.ocsf.jsonl`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// This --format flag hides the global one, because its
			// values are not table and json.
			ocsfOut := false
			switch format {
			case "", "sandpit", "json":
			case "ocsf":
				ocsfOut = true
			default:
				return usagef(cmd, "unknown format %q: use sandpit or ocsf", format)
			}
			list, err := eventTypeList(types)
			if err != nil {
				return usagef(cmd, "%v", err)
			}
			for _, t := range list {
				if !ocsf.KnownType(t) {
					a.warnf("%q is not a known event type. The daemon can send no events of this type.", t)
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			filter := client.EventFilter{
				Types:       list,
				Sandbox:     sandbox,
				OnReconnect: func(err error) { a.infof("The event stream broke (%v). Connecting again...", err) },
			}
			if ocsfOut {
				stream, err := c.OCSFEvents(ctx, filter)
				if err != nil {
					return err
				}
				defer stream.Close()
				w := &ocsfLines{a: a}
				for {
					raw, err := stream.Next()
					if err != nil {
						if ctx.Err() != nil {
							return nil
						}
						return err
					}
					if err := w.write(raw); err != nil {
						return err
					}
				}
			}
			stream, err := c.Events(ctx, filter)
			if err != nil {
				return err
			}
			defer stream.Close()
			for {
				ev, err := stream.Next()
				if err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return err
				}
				if err := a.printJSONLine(ev); err != nil {
					return err
				}
			}
		},
	}
	cmd.Flags().StringArrayVar(&types, "type", nil, "show only events of this type (more than one time, or a list with commas)")
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "show only the events of this sandbox")
	cmd.Flags().StringVar(&format, "format", "sandpit", "output format: sandpit or ocsf")
	return cmd
}

// wrapWords breaks text into lines of at most width characters at the
// spaces, and puts indent at the start of each line.
func wrapWords(text, indent string, width int) string {
	var b strings.Builder
	line := indent
	for _, w := range strings.Fields(text) {
		if line != indent && len(line)+1+len(w) > width {
			b.WriteString(line + "\n")
			line = indent
		}
		if line != indent {
			line += " "
		}
		line += w
	}
	b.WriteString(line)
	return b.String()
}

// eventTypeList returns the event types of the --type flags. A flag can
// hold a list with commas. It removes empty names and names that occur
// two times.
func eventTypeList(flags []string) ([]string, error) {
	var list []string
	for _, f := range flags {
		for _, t := range strings.Split(f, ",") {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			if !validEventType(t) {
				return nil, fmt.Errorf("bad --type %q: use an event type such as network.decision", oneLine(t))
			}
			if !slices.Contains(list, t) {
				list = append(list, t)
			}
		}
	}
	return list, nil
}

// validEventType tells if t has the form of an event type: lower-case
// letters, digits, dots, hyphens and underscores.
func validEventType(t string) bool {
	if t == "" || len(t) > maxEventType {
		return false
	}
	for _, r := range t {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// ocsfAction returns the action_id of an OCSF record, or 0.
func ocsfAction(raw []byte) int {
	var r struct {
		ActionID int `json:"action_id"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return 0
	}
	return r.ActionID
}

// readOCSFLines calls fn for each line of r. A line can have at most
// maxOCSFLine bytes. fn must not keep the line after it returns.
func readOCSFLines(r io.Reader, fn func([]byte) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxOCSFLine+1)
	for sc.Scan() {
		if err := fn(sc.Bytes()); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return fmt.Errorf("the daemon sent an OCSF record that is larger than %d bytes", maxOCSFLine)
		}
		return fmt.Errorf("read the OCSF records: %w", err)
	}
	return nil
}

// ocsfLines writes OCSF records to the output, one on each line. The
// policy log uses it to join the history and the event stream: history
// writes the records of the history and remembers the newest ones, and
// write then skips a record of the stream that the history had. The key of
// a record is its JSON without the metadata, because the two sources give
// different metadata for the same decision.
type ocsfLines struct {
	a *app
	// last is the time of the newest record of the history, and seen
	// holds the keys of the records of the history at that time.
	last time.Time
	seen map[string]bool
}

// history writes one record of the history and remembers it. It writes
// each record, also two records that are the same, because each one is a
// decision.
func (w *ocsfLines) history(line []byte) error {
	b, err := normalOCSF(line)
	if err != nil || b == nil {
		return err
	}
	if key, t, ok := ocsfKey(b); ok {
		if t.After(w.last) {
			w.last, w.seen = t, map[string]bool{}
		}
		if t.Equal(w.last) {
			w.seen[key] = true
		}
	}
	return w.out(b)
}

// write writes one OCSF record. It skips an empty line. After history, it
// skips a record that is older than the newest record of the history, and
// a record of the same time that the history had. It compares only with
// the history, not with the records that it wrote before, because the
// stream can send a decision a little after a newer one.
func (w *ocsfLines) write(line []byte) error {
	b, err := normalOCSF(line)
	if err != nil || b == nil {
		return err
	}
	if !w.last.IsZero() {
		if key, t, ok := ocsfKey(b); ok && (t.Before(w.last) || t.Equal(w.last) && w.seen[key]) {
			return nil
		}
	}
	return w.out(b)
}

func (w *ocsfLines) out(b []byte) error {
	_, err := w.a.out.Write(append(safeJSON(b), '\n'))
	return err
}

// normalOCSF returns an OCSF record as compact JSON. It returns nil for an
// empty line. A line that is not a JSON object is an error. The error does
// not hold the line.
func normalOCSF(line []byte) ([]byte, error) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return nil, nil
	}
	if !utf8.Valid(line) {
		// Decode and encode the record again, so that each bad byte
		// becomes U+FFFD. Numbers keep all their digits.
		d := json.NewDecoder(bytes.NewReader(line))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil || d.More() {
			return nil, errors.New("the daemon sent an OCSF record that is not JSON")
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return nil, errors.New("the daemon sent an OCSF record that is not JSON")
		}
		line = bytes.TrimSpace(buf.Bytes())
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, line); err != nil {
		return nil, errors.New("the daemon sent an OCSF record that is not JSON")
	}
	b := buf.Bytes()
	if len(b) == 0 || b[0] != '{' {
		return nil, errors.New("the daemon sent an OCSF record that is not a JSON object")
	}
	return b, nil
}

// ocsfKey returns the key and the time of an OCSF record for ocsfLines.
// The time is metadata.original_time (nanoseconds), or time
// (milliseconds) when the record has no original_time. The key is the
// record without metadata, and without the uid of the finding, which can
// come from the sequence number of the event.
func ocsfKey(b []byte) (key string, t time.Time, ok bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return "", time.Time{}, false
	}
	ms, err := strconv.ParseInt(string(m["time"]), 10, 64)
	if err != nil {
		return "", time.Time{}, false
	}
	t = time.UnixMilli(ms)
	var meta struct {
		OriginalTime string `json:"original_time"`
	}
	if json.Unmarshal(m["metadata"], &meta) == nil && meta.OriginalTime != "" {
		if ot, err := time.Parse(time.RFC3339Nano, meta.OriginalTime); err == nil {
			t = ot
		}
	}
	delete(m, "metadata")
	if raw, found := m["finding_info"]; found {
		var fi map[string]json.RawMessage
		if json.Unmarshal(raw, &fi) == nil {
			delete(fi, "uid")
			if nb, err := json.Marshal(fi); err == nil {
				m["finding_info"] = nb
			}
		}
	}
	kb, err := json.Marshal(m)
	if err != nil {
		return "", time.Time{}, false
	}
	return string(kb), t, true
}
