package guestproto

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
)

func TestAgentStateFrame(t *testing.T) {
	in := AgentState{State: agentstate.WaitingPermission, Source: agentstate.SourceHook, Message: "Permission to use Bash", AgeMS: 1500, Seq: 7}
	var b bytes.Buffer
	if err := WriteAgentState(&b, in); err != nil {
		t.Fatal(err)
	}
	got, err := ReadAgentState(&b)
	if err != nil || got != in || got.Age() != 1500*time.Millisecond {
		t.Errorf("ReadAgentState = %+v, %v; want %+v", got, err, in)
	}
	if _, err := ReadAgentState(&b); !errors.Is(err, io.EOF) {
		t.Errorf("the end of the stream gives %v, want EOF", err)
	}
	// The longest message with the characters that need most bytes fits.
	in.Message = strings.Repeat("\U0001F600", agentstate.MaxMessage)
	in.AgeMS = 1 << 62
	b.Reset()
	if err := WriteAgentState(&b, in); err != nil {
		t.Fatal(err)
	}
	if got, err = ReadAgentState(&b); err != nil || got.Message != in.Message || got.Age() != maxAgentStateAge {
		t.Errorf("a long message gives %+v, %v", got, err)
	}
}

func TestReadAgentStateBad(t *testing.T) {
	for _, s := range []string{
		``, `null`, `[]`, `{}`, `{"state":"dancing","source":"hook","seq":1}`,
		`{"state":"idle","source":"rumour","seq":1}`, `{"state":"idle","source":"hook"}`,
		`{"state":"idle","source":"hook","seq":-1}`,
		`{"state":"idle","source":"hook","seq":1,"message":"` + strings.Repeat("x", maxAgentStateFrame) + `"}`,
	} {
		var b bytes.Buffer
		if err := WriteFrame(&b, []byte(s)); err != nil {
			t.Fatal(err)
		}
		if got, err := ReadAgentState(&b); err == nil {
			t.Errorf("%.60s gives %+v, want an error", s, got)
		}
	}
	var b bytes.Buffer
	_ = WriteFrame(&b, []byte(`{"state":"idle","source":"hook","seq":1,"age_ms":-5,"message":"a\u001b]9;b\u0007\u202e"}`))
	got, err := ReadAgentState(&b)
	if err != nil || got.AgeMS != 0 || got.Message != "a ]9;b" {
		t.Errorf("the frame gives %+v, %v", got, err)
	}
}

func FuzzReadAgentState(f *testing.F) {
	f.Add([]byte("\x00\x00\x00\x2a" + `{"state":"idle","source":"hook","seq":1}  `))
	f.Fuzz(func(t *testing.T, p []byte) {
		s, err := ReadAgentState(bytes.NewReader(p))
		if err != nil {
			return
		}
		// A frame that the daemon accepts can go through again.
		var b bytes.Buffer
		if err := WriteAgentState(&b, s); err != nil {
			t.Fatalf("write %+v: %v", s, err)
		}
		if again, err := ReadAgentState(&b); err != nil || again != s {
			t.Fatalf("the frame changes from %+v to %+v, %v", s, again, err)
		}
	})
}
