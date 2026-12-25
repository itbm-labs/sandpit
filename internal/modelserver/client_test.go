package modelserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/modelserver/modeltest"
)

func endpoint(t *testing.T, provider, url string) Endpoint {
	t.Helper()
	e, err := Parse(provider, url)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestModels(t *testing.T) {
	s := modeltest.New([]string{"coder:30b", "tiny:latest"})
	defer s.Close()
	var c Client
	for _, p := range []string{Ollama, AnthropicCompatible} {
		got, err := c.Models(t.Context(), endpoint(t, p, s.URL))
		if err != nil {
			t.Fatal(err)
		}
		if want := []Model{{Name: "coder:30b"}, {Name: "tiny:latest"}}; !slices.Equal(got, want) {
			t.Errorf("the models of %s = %v; want %v", p, got, want)
		}
	}
	r := s.Requests()[0]
	if r.Method != "GET" || r.Path != "/v1/models" || r.Key != "" {
		t.Errorf("the request = %+v", r)
	}
}

func TestModelsErrors(t *testing.T) {
	// A port that nobody listens on.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := "http://" + l.Addr().String()
	l.Close()
	var c Client
	if _, err := c.Models(t.Context(), endpoint(t, Ollama, free)); err == nil || errors.Is(err, ErrNoList) || strings.Contains(err.Error(), "dial") {
		t.Errorf("no server: %v", err)
	}

	key := modeltest.New([]string{"a"}, modeltest.WithKey("k"))
	defer key.Close()
	var status *StatusError
	if _, err := c.Models(t.Context(), endpoint(t, VLLM, key.URL)); !errors.Is(err, ErrNoList) || !errors.As(err, &status) || status.Status != 401 {
		t.Errorf("a server with a key: %v", err)
	}

	stop := make(chan struct{})
	mux := http.NewServeMux()
	redirected := false
	mux.HandleFunc("/other", func(http.ResponseWriter, *http.Request) { redirected = true })
	mux.HandleFunc("/moved/v1/models", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/other", http.StatusFound) })
	mux.HandleFunc("/html/v1/models", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html></html>") })
	mux.HandleFunc("/object/v1/models", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"error":"x"}`) })
	mux.HandleFunc("/large/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data":[{"id":%q}]}`, strings.Repeat("a", maxList))
	})
	mux.HandleFunc("/slow/v1/models", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer close(stop)
	for path, want := range map[string]error{"/html": ErrNotServer, "/object": ErrNotServer, "/large": ErrNotServer, "/none": ErrNoList} {
		if _, err := c.Models(t.Context(), endpoint(t, VLLM, srv.URL+path)); !errors.Is(err, want) {
			t.Errorf("%s: %v; want %v", path, err, want)
		}
	}
	if _, err := c.Models(t.Context(), endpoint(t, VLLM, srv.URL+"/moved")); !errors.As(err, &status) || status.Status != 302 || redirected {
		t.Errorf("a redirect: %v, followed %v", err, redirected)
	}
	c.Timeout = 50 * time.Millisecond
	if _, err := c.Models(t.Context(), endpoint(t, VLLM, srv.URL+"/slow")); err == nil || err.Error() != "no answer in time" {
		t.Errorf("a slow server: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Models(ctx, endpoint(t, VLLM, srv.URL)); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled check: %v", err)
	}
}

func TestParseModels(t *testing.T) {
	got, err := parseModels([]byte(`{"data":[
		{"id":"vllm","max_model_len":32768},
		{"id":"router","context_length":1048576},
		{"id":"llama","meta":{"n_ctx":65536,"n_ctx_train":131072}},
		{"id":"train","meta":{"n_ctx_train":131072}},
		{"id":"small","max_model_len":12},
		{"id":"negative","max_model_len":-5},
		{"id":"huge","max_model_len":1e300},
		{"id":"bad\u001b[31mname"},
		{"id":""}
	]}`))
	want := []Model{{"vllm", 32768}, {"router", 1048576}, {"llama", 65536}, {Name: "train"}, {Name: "small"}, {Name: "negative"}, {Name: "huge"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("parseModels = %v, %v; want %v", got, err, want)
	}
	if got, err := parseModels([]byte(`{"data":[]}`)); err != nil || len(got) != 0 {
		t.Errorf("no models: %v, %v", got, err)
	}
}

func TestFind(t *testing.T) {
	models := []Model{{Name: "tiny:latest"}, {Name: "hub.example/a/b"}, {Name: "coder:30b"}}
	ollama, _ := Lookup(Ollama)
	vllm, _ := Lookup(VLLM)
	for _, tc := range []struct {
		p    Provider
		name string
		want string
	}{
		{ollama, "tiny", "tiny:latest"},
		{ollama, "tiny:latest", "tiny:latest"},
		{ollama, "hub.example/a/b:latest", "hub.example/a/b"},
		{ollama, "coder", ""},
		{ollama, "coder:30b", "coder:30b"},
		{vllm, "tiny", ""},
	} {
		m, ok := tc.p.Find(models, tc.name)
		if m.Name != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: Find(%q) = %q, %v; want %q", tc.p.Name, tc.name, m.Name, ok, tc.want)
		}
	}
	if got := NameList(models, "coder"); got != "coder:30b, tiny:latest, hub.example/a/b" {
		t.Errorf("NameList = %q", got)
	}
	var many []Model
	for i := range 12 {
		many = append(many, Model{Name: fmt.Sprintf("m%d", i)})
	}
	if got := NameList(many, ""); got != "m0, m1, m2, m3, m4, m5, m6, m7 and 4 more" {
		t.Errorf("NameList = %q", got)
	}
}

func FuzzParseModels(f *testing.F) {
	f.Add([]byte(`{"data":[{"id":"a","max_model_len":32768,"meta":{"n_ctx":1}}]}`))
	f.Add([]byte(`{"data":null}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		models, err := parseModels(data)
		if err != nil {
			return
		}
		for _, m := range models {
			if CheckName(m.Name) != nil || CheckContext(m.Context) != nil {
				t.Errorf("a model that is not valid: %+v", m)
			}
		}
	})
}

func FuzzParse(f *testing.F) {
	f.Add("http://localhost:11434/v1")
	f.Add("https://[fd00::1]:8000/a/v1/")
	f.Fuzz(func(t *testing.T, s string) {
		e, err := Parse(VLLM, s)
		if err != nil {
			return
		}
		again, err := Parse(VLLM, e.String())
		if err != nil || again.OpenAIURL() != e.OpenAIURL() || again.HostPort() != e.HostPort() {
			t.Errorf("Parse(%q) = %q, and then %q: %v", s, e, again, err)
		}
	})
}
