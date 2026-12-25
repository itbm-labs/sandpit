// Package modeltest is a small fake model server for tests. It speaks the
// three wire formats that local model servers have: OpenAI chat
// completions, OpenAI responses, and Anthropic messages, each with and
// without streaming.
//
// The server has no model. Each answer is a fixed text, so that a test
// with a real agent program can look for the text in the output of the
// agent. The server records each request, so that a test can check the
// model name, the path and the key that the agent used.
package modeltest

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

// Reply is the text of each answer. It has no space, because a terminal
// agent can break a line at a space.
const Reply = "sandpit-fake-model-answer"

// maxBody is the size limit of a request body.
const maxBody = 16 << 20

// Request is one request that the server got.
type Request struct {
	Method string
	Path   string
	// Model is the model name in the body.
	Model string
	// Stream tells if the body asked for a stream.
	Stream bool
	// Key is the key of the request: the bearer token, or the value of the
	// x-api-key header.
	Key string
	// Host is the Host header.
	Host string
	// Body is the body of the request.
	Body []byte
}

// Server is a fake model server.
type Server struct {
	// URL is the base URL with no path, for example
	// "http://127.0.0.1:43211".
	URL string

	http   *httptest.Server
	models []string
	key    string

	mu       sync.Mutex
	requests []Request
}

// Option changes the server.
type Option func(*Server)

// WithKey makes a server that refuses a request without the key.
func WithKey(key string) Option { return func(s *Server) { s.key = key } }

// New starts a server on a free port of 127.0.0.1 that has the models. The
// caller must close it.
func New(models []string, opts ...Option) *Server {
	s := &Server{models: models}
	for _, o := range opts {
		o(s)
	}
	s.http = httptest.NewServer(s)
	s.URL = s.http.URL
	return s
}

// NewOn is New with a listener of the caller.
func NewOn(l net.Listener, models []string, opts ...Option) *Server {
	s := &Server{models: models}
	for _, o := range opts {
		o(s)
	}
	s.http = httptest.NewUnstartedServer(s)
	_ = s.http.Listener.Close()
	s.http.Listener = l
	s.http.Start()
	s.URL = s.http.URL
	return s
}

// Close stops the server.
func (s *Server) Close() { s.http.Close() }

// Port returns the TCP port of the server.
func (s *Server) Port() int { return s.http.Listener.Addr().(*net.TCPAddr).Port }

// Requests returns the requests that the server got up to now.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// ServeHTTP answers one request.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var in struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &in)
	key := r.Header.Get("X-Api-Key")
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		key = v
	}
	s.mu.Lock()
	s.requests = append(s.requests, Request{
		Method: r.Method, Path: r.URL.Path, Model: in.Model, Stream: in.Stream,
		Key: key, Host: r.Host, Body: body,
	})
	s.mu.Unlock()

	if s.key != "" && key != s.key {
		writeJSON(w, http.StatusUnauthorized, errorBody("invalid api key"))
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/models":
		data := []any{}
		for _, m := range s.models {
			data = append(data, map[string]any{"id": m, "object": "model", "created": 1, "owned_by": "library"})
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
		return
	case "POST /v1/chat/completions", "POST /v1/responses", "POST /v1/messages", "POST /v1/messages/count_tokens":
	case "GET /", "HEAD /":
		w.WriteHeader(http.StatusOK)
		return
	default:
		writeJSON(w, http.StatusNotFound, errorBody("no such path: "+r.URL.Path))
		return
	}
	if !s.has(in.Model) {
		writeJSON(w, http.StatusNotFound, errorBody(fmt.Sprintf("model %q not found", in.Model)))
		return
	}
	switch r.URL.Path {
	case "/v1/chat/completions":
		chat(w, in.Model, in.Stream)
	case "/v1/responses":
		responses(w, in.Model, in.Stream)
	case "/v1/messages":
		messages(w, in.Model, in.Stream)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"input_tokens": 10})
	}
}

func (s *Server) has(model string) bool {
	for _, m := range s.models {
		if m == model {
			return true
		}
	}
	return false
}

// errorBody is an error that a client of each wire format can read.
func errorBody(msg string) map[string]any {
	return map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "not_found_error", "message": msg, "code": "model_not_found"},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// events writes server-sent events.
type events struct{ w http.ResponseWriter }

func newEvents(w http.ResponseWriter) events {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	return events{w}
}

// send writes one event. An empty name writes no event line.
func (e events) send(name string, v any) {
	b, _ := json.Marshal(v)
	if name != "" {
		fmt.Fprintf(e.w, "event: %s\n", name)
	}
	fmt.Fprintf(e.w, "data: %s\n\n", b)
	if f, ok := e.w.(http.Flusher); ok {
		f.Flush()
	}
}

// parts splits the answer, so that a stream has more than one piece.
func parts() []string {
	half := len(Reply) / 2
	return []string{Reply[:half], Reply[half:]}
}

// chat answers in the format of OpenAI chat completions.
func chat(w http.ResponseWriter, model string, stream bool) {
	usage := map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
	head := func(object string, choice map[string]any) map[string]any {
		return map[string]any{
			"id": "chatcmpl-1", "object": object, "created": time.Now().Unix(), "model": model,
			"choices": []any{choice},
		}
	}
	if !stream {
		out := head("chat.completion", map[string]any{
			"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": Reply},
		})
		out["usage"] = usage
		writeJSON(w, http.StatusOK, out)
		return
	}
	e := newEvents(w)
	delta := func(d map[string]any, finish any) map[string]any {
		return head("chat.completion.chunk", map[string]any{"index": 0, "delta": d, "finish_reason": finish})
	}
	e.send("", delta(map[string]any{"role": "assistant", "content": ""}, nil))
	for _, p := range parts() {
		e.send("", delta(map[string]any{"content": p}, nil))
	}
	last := delta(map[string]any{}, "stop")
	last["usage"] = usage
	e.send("", last)
	fmt.Fprint(w, "data: [DONE]\n\n")
}

// responses answers in the format of OpenAI responses.
func responses(w http.ResponseWriter, model string, stream bool) {
	text := func(s string) map[string]any {
		return map[string]any{"type": "output_text", "text": s, "annotations": []any{}}
	}
	item := func(status string, content ...any) map[string]any {
		if content == nil {
			content = []any{}
		}
		return map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "status": status, "content": content}
	}
	body := func(status string, output ...any) map[string]any {
		if output == nil {
			output = []any{}
		}
		return map[string]any{
			"id": "resp_1", "object": "response", "created_at": time.Now().Unix(),
			"status": status, "model": model, "output": output,
			"usage": map[string]any{
				"input_tokens": 10, "input_tokens_details": map[string]any{"cached_tokens": 0},
				"output_tokens": 5, "output_tokens_details": map[string]any{"reasoning_tokens": 0},
				"total_tokens": 15,
			},
		}
	}
	if !stream {
		writeJSON(w, http.StatusOK, body("completed", item("completed", text(Reply))))
		return
	}
	e := newEvents(w)
	n := 0
	send := func(name string, v map[string]any) {
		v["type"] = name
		v["sequence_number"] = n
		n++
		e.send(name, v)
	}
	at := func(v map[string]any) map[string]any {
		v["output_index"] = 0
		v["content_index"] = 0
		v["item_id"] = "msg_1"
		return v
	}
	send("response.created", map[string]any{"response": body("in_progress")})
	send("response.in_progress", map[string]any{"response": body("in_progress")})
	send("response.output_item.added", map[string]any{"output_index": 0, "item": item("in_progress")})
	send("response.content_part.added", at(map[string]any{"part": text("")}))
	for _, p := range parts() {
		send("response.output_text.delta", at(map[string]any{"delta": p}))
	}
	send("response.output_text.done", at(map[string]any{"text": Reply}))
	send("response.content_part.done", at(map[string]any{"part": text(Reply)}))
	send("response.output_item.done", map[string]any{"output_index": 0, "item": item("completed", text(Reply))})
	send("response.completed", map[string]any{"response": body("completed", item("completed", text(Reply)))})
}

// messages answers in the format of Anthropic messages.
func messages(w http.ResponseWriter, model string, stream bool) {
	message := func(stop any, content ...any) map[string]any {
		if content == nil {
			content = []any{}
		}
		return map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": model,
			"content": content, "stop_reason": stop, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		}
	}
	if !stream {
		writeJSON(w, http.StatusOK, message("end_turn", map[string]any{"type": "text", "text": Reply}))
		return
	}
	e := newEvents(w)
	send := func(name string, v map[string]any) {
		v["type"] = name
		e.send(name, v)
	}
	send("message_start", map[string]any{"message": message(nil)})
	send("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	for _, p := range parts() {
		send("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": p}})
	}
	send("content_block_stop", map[string]any{"index": 0})
	send("message_delta", map[string]any{
		"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 5},
	})
	send("message_stop", map[string]any{})
}
