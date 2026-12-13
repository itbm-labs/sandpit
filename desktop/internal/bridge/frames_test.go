package bridge

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestParseOpen(t *testing.T) {
	good := []struct {
		in   string
		want OpenRequest
	}{
		{`{"exec_id":"abc123.4f2e","cols":80,"rows":24}`, OpenRequest{"abc123.4f2e", 80, 24}},
		{`{"exec_id":"abc123.agent"}`, OpenRequest{"abc123.agent", 0, 0}},
		{` {"exec_id":"a","cols":1000,"rows":1} `, OpenRequest{"a", 1000, 1}},
	}
	for _, c := range good {
		got, err := ParseOpen([]byte(c.in))
		if err != nil || got != c.want {
			t.Errorf("ParseOpen(%s) = %+v, %v", c.in, got, err)
		}
	}
	bad := []string{
		``,
		`null`,
		`[]`,
		`{}`,
		`{"exec_id":""}`,
		`{"exec_id":"a b"}`,
		`{"exec_id":"a/b"}`,
		`{"exec_id":"a\u0000"}`,
		`{"exec_id":"` + strings.Repeat("a", 257) + `"}`,
		`{"exec_id":"a","cols":0,"rows":24}`,
		`{"exec_id":"a","cols":80}`,
		`{"exec_id":"a","cols":1001,"rows":24}`,
		`{"exec_id":"a","cols":-1,"rows":-1}`,
		`{"exec_id":"a","extra":1}`,
		`{"exec_id":"a"} {"exec_id":"b"}`,
		`{"exec_id":"a"}x`,
		`{"exec_id":"a","cols":"80","rows":24}`,
		`{"exec_id":"a","pad":"` + strings.Repeat("x", MaxOpenFrame) + `"}`,
	}
	for _, in := range bad {
		if got, err := ParseOpen([]byte(in)); err == nil {
			t.Errorf("ParseOpen(%.60s) = %+v, want an error", in, got)
		}
	}
}

func TestDecodeClientFrame(t *testing.T) {
	f, err := DecodeClientFrame(append([]byte{FrameStdin}, "ls\r"...))
	if err != nil || f.Type != FrameStdin || string(f.Data) != "ls\r" {
		t.Errorf("stdin: %+v, %v", f, err)
	}
	f, err = DecodeClientFrame(append([]byte{FrameStdin}, bytes.Repeat([]byte("a"), MaxStdin)...))
	if err != nil || len(f.Data) != MaxStdin {
		t.Errorf("largest stdin: %d bytes, %v", len(f.Data), err)
	}
	f, err = DecodeClientFrame(append([]byte{FrameResize}, `{"cols":120,"rows":40}`...))
	if err != nil || f.Cols != 120 || f.Rows != 40 {
		t.Errorf("resize: %+v, %v", f, err)
	}
	for _, sig := range Signals {
		f, err = DecodeClientFrame(append([]byte{FrameSignal}, `{"signal":"`+sig+`"}`...))
		if err != nil || f.Signal != sig {
			t.Errorf("signal %s: %+v, %v", sig, f, err)
		}
	}
	bad := [][]byte{
		nil,
		{},
		append([]byte{FrameStdin}, bytes.Repeat([]byte("a"), MaxStdin+1)...),
		append([]byte{FrameResize}, `{"cols":0,"rows":40}`...),
		append([]byte{FrameResize}, `{"cols":80,"rows":1001}`...),
		append([]byte{FrameResize}, `{"cols":80}`...),
		append([]byte{FrameResize}, `{"cols":80,"rows":24,"x":1}`...),
		append([]byte{FrameResize}, `not json`...),
		append([]byte{FrameResize}, `{"cols":80,"rows":24`+strings.Repeat(" ", 300)+`}`...),
		append([]byte{FrameSignal}, `{"signal":"SIGKILL"}`...),
		append([]byte{FrameSignal}, `{"signal":"sigint"}`...),
		append([]byte{FrameSignal}, `{}`...),
		{FrameStdout, 'x'},
		{FrameStderr, 'x'},
		{FrameExit},
		{5},
		{FrameError, 'x'},
		{200},
	}
	for _, b := range bad {
		if f, err := DecodeClientFrame(b); err == nil {
			t.Errorf("DecodeClientFrame(%.40q) = %+v, want an error", b, f)
		}
	}
}

func TestOutputFrames(t *testing.T) {
	b := exitFrame(3)
	var ex struct {
		ExitCode *int `json:"exit_code"`
	}
	if b[0] != FrameExit || json.Unmarshal(b[1:], &ex) != nil || ex.ExitCode == nil || *ex.ExitCode != 3 {
		t.Errorf("exit frame = %q", b)
	}
	e := errorFrame("bad\x1b[2Jtext‮" + strings.Repeat("x", 3000))
	if e[0] != FrameError || bytes.ContainsAny(e[1:], "\x1b") || bytes.Contains(e[1:], []byte("‮")) || len(e) > 1+maxErrorText+3 {
		t.Errorf("error frame = %.80q (%d bytes)", e, len(e))
	}
}

func FuzzDecodeClientFrame(f *testing.F) {
	f.Add([]byte{FrameStdin, 'l', 's', '\r'})
	f.Add(append([]byte{FrameResize}, `{"cols":80,"rows":24}`...))
	f.Add(append([]byte{FrameSignal}, `{"signal":"SIGINT"}`...))
	f.Add(append([]byte{FrameSignal}, `{"signal":"SIGINT","x":1}`...))
	f.Add([]byte{5})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		fr, err := DecodeClientFrame(b)
		if err != nil {
			return
		}
		switch fr.Type {
		case FrameStdin:
			if len(fr.Data) > MaxStdin || !bytes.Equal(fr.Data, b[1:]) {
				t.Fatalf("stdin of %d bytes", len(fr.Data))
			}
		case FrameResize:
			if !validSize(fr.Cols, fr.Rows) {
				t.Fatalf("size %dx%d", fr.Cols, fr.Rows)
			}
		case FrameSignal:
			if !slices.Contains(Signals, fr.Signal) {
				t.Fatalf("signal %q", fr.Signal)
			}
		default:
			t.Fatalf("frame type %d accepted", fr.Type)
		}
	})
}

func FuzzParseOpen(f *testing.F) {
	f.Add([]byte(`{"exec_id":"abc.agent","cols":80,"rows":24}`))
	f.Add([]byte(`{"exec_id":"abc.1"}`))
	f.Add([]byte(`{"exec_id":"a","cols":1001,"rows":1}`))
	f.Add([]byte(`{"exec_id":"a"} 1`))
	f.Fuzz(func(t *testing.T, b []byte) {
		req, err := ParseOpen(b)
		if err != nil {
			return
		}
		if len(b) > MaxOpenFrame || !validExecID(req.ExecID) {
			t.Fatalf("accepted %q", b)
		}
		if !(req.Cols == 0 && req.Rows == 0) && !validSize(req.Cols, req.Rows) {
			t.Fatalf("size %dx%d", req.Cols, req.Rows)
		}
	})
}
