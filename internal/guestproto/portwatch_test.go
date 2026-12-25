package guestproto

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPortListRoundTrip(t *testing.T) {
	want := PortList{Ports: []ListenPort{{Port: 3000, Process: "node"}, {Port: 8080}, {Port: 54545, Process: "claude", Agent: true}}, More: true}
	var buf bytes.Buffer
	if err := WritePortList(&buf, want); err != nil {
		t.Fatal(err)
	}
	if err := WritePortList(&buf, PortList{}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPortList(&buf)
	if err != nil || !got.Equal(want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got, err := ReadPortList(&buf); err != nil || !got.Equal(PortList{}) {
		t.Fatalf("the empty list: %+v, %v", got, err)
	}
	if _, err := ReadPortList(&buf); !errors.Is(err, io.EOF) {
		t.Fatalf("the end: %v", err)
	}
}

func TestPortListRefused(t *testing.T) {
	many := make([]ListenPort, MaxPortList+1)
	for i := range many {
		many[i].Port = uint16(i + 1)
	}
	for name, l := range map[string]PortList{
		"too many":     {Ports: many},
		"port 0":       {Ports: []ListenPort{{Port: 0}}},
		"not sorted":   {Ports: []ListenPort{{Port: 2}, {Port: 1}}},
		"twice":        {Ports: []ListenPort{{Port: 2}, {Port: 2}}},
		"long process": {Ports: []ListenPort{{Port: 2, Process: strings.Repeat("x", MaxPortProcess+1)}}},
		"escape":       {Ports: []ListenPort{{Port: 2, Process: "a\x1b[2J"}}},
		"bidi":         {Ports: []ListenPort{{Port: 2, Process: "a\u202eb"}}},
	} {
		var buf bytes.Buffer
		if err := WritePortList(&buf, l); err == nil || buf.Len() != 0 {
			t.Errorf("%s: WritePortList = %v, %d bytes", name, err, buf.Len())
		}
		// A guest that does not use WritePortList.
		if err := WriteJSON(&buf, l); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadPortList(&buf); err == nil || strings.ContainsAny(err.Error(), "\x1b\u202e") {
			t.Errorf("%s: ReadPortList = %v", name, err)
		}
	}
	for name, frame := range map[string]string{"null": "null", "list": "[]", "text": "x", "negative": `{"ports":[{"port":-1}]}`, "large port": `{"ports":[{"port":65536}]}`} {
		var buf bytes.Buffer
		if err := WriteFrame(&buf, []byte(frame)); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadPortList(&buf); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := ReadPortList(bytes.NewReader([]byte{0, 1, 0, 0, 'x'})); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a large frame: %v", err)
	}
}

// FuzzReadPortList checks that the daemon takes no list that breaks the
// limits, whatever the guest writes.
func FuzzReadPortList(f *testing.F) {
	f.Add([]byte(`{"ports":[{"port":3000,"process":"node"}],"more":true}`))
	f.Add([]byte(`{"ports":[{"port":1},{"port":1}]}`))
	f.Add([]byte(`{"ports":[{"port":1,"process":"\u202e"}]}`))
	f.Add([]byte(`{"ports":null}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > MaxFrame {
			return
		}
		var buf bytes.Buffer
		if err := WriteFrame(&buf, b); err != nil {
			t.Fatal(err)
		}
		l, err := ReadPortList(&buf)
		if err != nil {
			if strings.ContainsFunc(err.Error(), isDisplayControl) {
				t.Fatalf("the error has a control character: %q", err)
			}
			return
		}
		if len(l.Ports) > MaxPortList {
			t.Fatalf("%d ports", len(l.Ports))
		}
		if !slices.IsSortedFunc(l.Ports, func(a, b ListenPort) int { return int(a.Port) - int(b.Port) }) {
			t.Fatal("the ports are not sorted")
		}
		for _, p := range l.Ports {
			if p.Port == 0 || len(p.Process) > MaxPortProcess || !utf8.ValidString(p.Process) || strings.ContainsFunc(p.Process, isDisplayControl) {
				t.Fatalf("a bad port %+v", p)
			}
		}
		var again bytes.Buffer
		if err := WritePortList(&again, l); err != nil {
			t.Fatalf("an accepted list cannot be written: %v", err)
		}
	})
}
