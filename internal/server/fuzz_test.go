package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func FuzzCheckClientFrame(f *testing.F) {
	f.Add(byte(0), []byte("abc"))
	f.Add(byte(3), []byte(`{"cols":80,"rows":24}`))
	f.Add(byte(6), []byte(`{"signal":"SIGINT"}`))
	f.Add(byte(5), []byte{})
	f.Fuzz(func(t *testing.T, typ byte, payload []byte) {
		out, b, ok := checkClientFrame(typ, payload)
		if !ok {
			return
		}
		if out != typ {
			t.Fatalf("type %d became %d", typ, out)
		}
		switch typ {
		case guestproto.FrameResize:
			var rz guestproto.Resize
			if err := json.Unmarshal(b, &rz); err != nil || rz.Cols <= 0 || rz.Rows <= 0 || rz.Cols >= maxTermSize || rz.Rows >= maxTermSize {
				t.Fatalf("bad resize %q", b)
			}
		case guestproto.FrameSignal:
			var sg guestproto.Signal
			if err := json.Unmarshal(b, &sg); err != nil || !validSignalName(sg.Signal) {
				t.Fatalf("bad signal %q", b)
			}
		case guestproto.FrameStdin:
			if !bytes.Equal(b, payload) {
				t.Fatal("stdin changed")
			}
		case guestproto.FrameCloseStdin:
			if len(b) != 0 {
				t.Fatal("close-stdin has a payload")
			}
		default:
			t.Fatalf("type %d passed", typ)
		}
	})
}

func FuzzParseExit(f *testing.F) {
	f.Add([]byte(`{"exit_code":0}`))
	f.Add([]byte(`{"exit_code":-1,"x":"y"}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		b, err := parseExit(data)
		if err != nil {
			return
		}
		var ex struct {
			ExitCode *int `json:"exit_code"`
		}
		if json.Unmarshal(b, &ex) != nil || ex.ExitCode == nil || strings.Contains(string(b), "\n") {
			t.Fatalf("bad exit payload %q", b)
		}
	})
}

func FuzzParseCheck(f *testing.F) {
	f.Add("https://api.github.com/user", "", "", "", 0)
	f.Add("", "registry.npmjs.org:443", "", "", 0)
	f.Add("", "[2001:db8::1]:22", "POST", "x", 0)
	f.Add("", "10.0.0.1", "", "", 22)
	f.Fuzz(func(t *testing.T, u, host, method, path string, port int) {
		req := api.PolicyCheckRequest{Url: &u, Host: &host, Method: &method, Path: &path}
		if port != 0 {
			req.Port = &port
		}
		tg, err := parseCheck(req)
		if err != nil {
			return
		}
		if tg.host == "" || tg.port == 0 {
			t.Fatalf("target %+v", tg)
		}
		if tg.http && (tg.method == "" || !strings.HasPrefix(tg.path, "/")) {
			t.Fatalf("HTTP target %+v", tg)
		}
	})
}

// FuzzDecodeJSON checks that a bad body never panics the server and never
// gets a success status with a bad body.
func FuzzDecodeJSON(f *testing.F) {
	f.Add([]byte(`{"decision":"allow","kind":"network","hosts":["a.com"]}`))
	f.Add([]byte(`{"decision":"allow"`))
	f.Add([]byte(`{"x":1}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		var v api.PolicyRuleCreate
		r := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		w := httptest.NewRecorder()
		err := decodeJSON(w, r, &v)
		if err == nil {
			// The body must be valid JSON with known fields only.
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.DisallowUnknownFields()
			var again api.PolicyRuleCreate
			if dec.Decode(&again) != nil {
				t.Fatalf("decodeJSON took a bad body %q", body)
			}
			return
		}
		if e := toAPIError(err); e.Status != http.StatusBadRequest && e.Status != http.StatusRequestEntityTooLarge {
			t.Fatalf("status %d for %q", e.Status, body)
		}
	})
}
