package sinks

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
)

// FuzzSyslogFrame checks that any event text gives a frame of one valid
// RFC 5424 message, so that text from a guest cannot add a message, break
// the framing or go past the size limits.
func FuzzSyslogFrame(f *testing.F) {
	f.Add("network.decision", "box", []byte(`{"seq":1}`), "host.example.com", 6, int64(1), uint8(0))
	f.Add("alert", "", []byte("{\n\"a\": \"b\"\n}"), "", 3, int64(0), uint8(1))
	f.Add("x y\n<13>1 - - - - - -", "a\r\nb", []byte("12 <13>1 injected\n"), "h o\x00st", -5, int64(-1), uint8(2))
	f.Add("", "", []byte{}, "\xff", 99, int64(1<<62), uint8(2))
	f.Add("t", "s", bytes.Repeat([]byte("x"), 70000), "h", 6, int64(5), uint8(2))
	f.Fuzz(func(t *testing.T, typ, sandbox string, body []byte, host string, sev int, unix int64, fr uint8) {
		e := events.Event{Seq: unix, Type: typ, Sandbox: sandbox}
		if unix > 0 {
			e.Time = time.Unix(unix%(1<<34), 0)
		}
		r := makeRecord(e, body)
		r.Severity = Severity(sev)
		if bytes.ContainsAny(r.JSON, "\r\n") {
			t.Fatalf("record has a line break: %q", r.JSON)
		}
		if len(r.JSON) > MaxRecord {
			t.Fatalf("record of %d bytes", len(r.JSON))
		}
		h := syslogField(host, maxHostname)
		framing := framing(fr % 3)
		frame := appendFrame([]byte("old"), r, h, 42, framing)
		if !bytes.HasPrefix(frame, []byte("old")) {
			t.Fatal("appendFrame changed dst")
		}
		frame = frame[len("old"):]
		var msg []byte
		switch framing {
		case frameOctet:
			br := bufio.NewReader(bytes.NewReader(frame))
			m, err := readOctetFrame(br)
			if err != nil {
				t.Fatalf("octet frame %q: %v", frame, err)
			}
			if br.Buffered() != 0 {
				t.Fatalf("octet frame has %d more bytes", br.Buffered())
			}
			msg = m
		case frameLine:
			if bytes.IndexByte(frame, '\n') != len(frame)-1 {
				t.Fatalf("line frame %q does not have one line break at the end", frame)
			}
			msg = frame[:len(frame)-1]
		case frameDatagram:
			if len(frame) > maxDatagram {
				t.Fatalf("datagram of %d bytes", len(frame))
			}
			msg = frame
		}
		m, err := parseSyslog(msg)
		if err != nil {
			t.Fatalf("message %q: %v", msg, err)
		}
		if want := syslogFacility*8 + min(max(sev, 0), 7); m.pri != want {
			t.Fatalf("PRI %d, want %d", m.pri, want)
		}
		if m.host != h || m.app != syslogApp || m.procID != strconv.Itoa(42) || m.msgID != syslogField(r.Type, maxMsgID) {
			t.Fatalf("header %+v", m)
		}
		if bytes.ContainsAny(m.body, "\r\n") {
			t.Fatalf("body has a line break: %q", m.body)
		}
		if bytes.Equal(m.body, r.JSON) {
			return
		}
		// Only a datagram that is too large gets the short record.
		if framing != frameDatagram {
			t.Fatalf("body %q, want %q", m.body, r.JSON)
		}
		var short struct {
			Truncated bool `json:"truncated"`
			Size      int  `json:"size"`
		}
		if err := json.Unmarshal(m.body, &short); err != nil || !short.Truncated || short.Size != len(r.JSON) {
			t.Fatalf("short record %q: %v", m.body, err)
		}
	})
}
