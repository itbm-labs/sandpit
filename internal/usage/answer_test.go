package usage

import (
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

// The bodies have text that looks like numbers of tokens, to show that the
// reader takes only the real ones.
const (
	anthropicStream = "event: message_start\r\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"model\":\"test-large-1\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":25,\"cache_creation_input_tokens\":300,\"cache_read_input_tokens\":4000,\"cache_creation\":{\"ephemeral_5m_input_tokens\":100,\"ephemeral_1h_input_tokens\":200},\"output_tokens\":1}}}\r\n\r\n" +
		"event: ping\r\ndata: {\"type\": \"ping\"}\r\n\r\n" +
		"event: content_block_delta\r\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"{\\\"usage\\\":{\\\"input_tokens\\\":999999}} \\\\\"}}\r\n\r\n" +
		"event: message_delta\r\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"usage\":{\"output_tokens\":7}},\"usage\":{\"output_tokens\":150,\"output_tokens_details\":{\"thinking_tokens\":50},\"iterations\":[{\"type\":\"message\",\"input_tokens\":7777}]}}\r\n\r\n" +
		"event: message_stop\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n"

	responsesStream = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\",\"model\":\"test-mini\",\"usage\":null}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"usage\",\"logprobs\":[]}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"output\":[{\"usage\":{\"input_tokens\":1}}],\"model\":\"test-mini\",\"usage\":{\"input_tokens\":1000,\"input_tokens_details\":{\"cached_tokens\":600,\"cache_write_tokens\":100},\"output_tokens\":200,\"output_tokens_details\":{\"reasoning_tokens\":120},\"total_tokens\":1200}}}\n\n"

	chatStream = "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"maker\\/test-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":null}\n\n" +
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"maker\\/test-chat\",\"choices\":[],\"usage\":{\"prompt_tokens\":90,\"completion_tokens\":10,\"total_tokens\":100,\"prompt_tokens_details\":{\"cached_tokens\":40}}}\n\ndata: [DONE]\n\n"

	geminiStream = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"a\"}]}}],\"usageMetadata\":{\"promptTokenCount\":100,\"candidatesTokenCount\":1,\"totalTokenCount\":101,\"promptTokensDetails\":[{\"modality\":\"TEXT\",\"tokenCount\":100}]},\"modelVersion\":\"test-pro\"}\n\n" +
		"data: {\"candidates\":[],\"usageMetadata\":{\"promptTokenCount\":100,\"cachedContentTokenCount\":30,\"toolUsePromptTokenCount\":5,\"candidatesTokenCount\":20,\"thoughtsTokenCount\":40,\"totalTokenCount\":165},\"modelVersion\":\"test-pro\"}\n\n"
)

var answers = []struct {
	name   string
	format Format
	body   string
	want   Answer
}{
	{"anthropic stream", FormatAnthropic, anthropicStream, Answer{"test-large-1", Tokens{Input: 25, Output: 150, CacheRead: 4000, CacheWrite: 300, CacheWrite1h: 200, Reasoning: 50}, true}},
	{"anthropic json", FormatAnthropic, `{"id":"m1","content":[{"type":"text","text":"a \"b\" [}"}],"model":"test-large-1","usage":{"input_tokens":5,"cache_read_input_tokens":null,"output_tokens":6}}`,
		Answer{"test-large-1", Tokens{Input: 5, Output: 6}, true}},
	{"responses stream", FormatOpenAI, responsesStream, Answer{"test-mini", Tokens{Input: 300, Output: 200, CacheRead: 600, CacheWrite: 100, Reasoning: 120}, true}},
	{"responses json", FormatOpenAI, "\n {\"model\": \"test-mini\", \"output\": [], \"usage\": {\"input_tokens\": 10, \"output_tokens\": 2}}\n", Answer{"test-mini", Tokens{Input: 10, Output: 2}, true}},
	{"chat stream", FormatOpenAI, chatStream, Answer{"maker/test-chat", Tokens{Input: 50, Output: 10, CacheRead: 40}, true}},
	{"chat stream with no usage", FormatOpenAI, "data: {\"model\":\"test-chat\",\"choices\":[]}\n\ndata: [DONE]\n\n", Answer{Model: "test-chat"}},
	{"chat stream with running totals", FormatOpenAI, runningStream(3) + "data: [DONE]\n\n", Answer{"test-chat", Tokens{Input: 100, Output: 30}, true}},
	{"chat stream with running totals and no mark at the end", FormatOpenAI, runningStream(2), Answer{"test-chat", Tokens{Input: 100, Output: 20}, true}},
	{"anthropic stream with an error", FormatAnthropic, anthropicStream[:strings.Index(anthropicStream, "event: message_delta")] + "event: error\r\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\"}}\r\n\r\n",
		Answer{"test-large-1", Tokens{Input: 25, Output: 1, CacheRead: 4000, CacheWrite: 300, CacheWrite1h: 200}, false}},
	{"gemini stream", FormatGemini, geminiStream, Answer{"test-pro", Tokens{Input: 75, Output: 60, CacheRead: 30, Reasoning: 40}, true}},
	{"gemini array", FormatGemini, `[{"usageMetadata":{"promptTokenCount":3},"modelVersion":"test-pro"},` + "\n" + `{"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4}}]`,
		Answer{"test-pro", Tokens{Input: 3, Output: 4}, true}},
	{"code assist stream", FormatGemini, "data: {\"response\":{\"modelVersion\":\"test-pro\",\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":4}},\"traceId\":\"1\"}\n\n",
		Answer{"test-pro", Tokens{Input: 3, Output: 4}, true}},
	{"data in two lines", FormatAnthropic, "data: {\"model\":\"test-a\",\ndata:\"usage\":{\"input_tokens\":1,\"output_tokens\":2}}\n\n", Answer{"test-a", Tokens{Input: 1, Output: 2}, true}},
	{"not a name of a model", FormatAnthropic, `{"model":"rm -rf \u001b[2J","usage":{"input_tokens":1,"output_tokens":2}}`, Answer{"", Tokens{Input: 1, Output: 2}, true}},
	{"bad numbers", FormatAnthropic, `{"model":"test-a","usage":{"input_tokens":-1,"output_tokens":1e99,"cache_read_input_tokens":99999999999999999999,"cache_creation_input_tokens":"5"}}`, Answer{Model: "test-a"}},
	{"not json", FormatOpenAI, "<html>usage</html>", Answer{}},
	{"empty", FormatOpenAI, "", Answer{}},
}

// runningStream is a chat stream of a server that sends the running totals
// in each chunk.
func runningStream(chunks int) string {
	var b strings.Builder
	for i := 1; i <= chunks; i++ {
		fmt.Fprintf(&b, "data: {\"model\":\"test-chat\",\"choices\":[ {\"index\":0,\"delta\":{\"content\":\"[DONE]\"}}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":%d}}\n\n", i*10)
	}
	return b.String()
}

func TestReader(t *testing.T) {
	for _, tt := range answers {
		t.Run(tt.name, func(t *testing.T) {
			// Each size of the pieces, also in the middle of a name, a number
			// or the end of a line.
			for size := 1; size <= len(tt.body)+1; size++ {
				r := newReader(tt.format)
				for b := []byte(tt.body); len(b) > 0; {
					n := min(size, len(b))
					r.write(b[:n])
					b = b[n:]
				}
				if got := r.answer(true); got != tt.want {
					t.Fatalf("pieces of %d bytes:\n got %+v\nwant %+v", size, got, tt.want)
				}
			}
		})
	}
}

// TestBodyEndsEarly tells that an answer that the agent stopped is not
// complete, and that the end of the last event is enough.
func TestBodyEndsEarly(t *testing.T) {
	cut := strings.Index(anthropicStream, "event: message_delta")
	for _, tt := range []struct {
		name string
		body string
		want Answer
	}{
		{"cut", anthropicStream[:cut], Answer{"test-large-1", Tokens{Input: 25, Output: 1, CacheRead: 4000, CacheWrite: 300, CacheWrite1h: 200}, false}},
		{"last event", anthropicStream, answers[0].want},
	} {
		var got []Answer
		// The error comes with the last bytes, and a second end is not one
		// more answer.
		b := NewBody(io.NopCloser(iotest.DataErrReader(strings.NewReader(tt.body))), Endpoint{Format: FormatAnthropic}, true, func(a Answer) { got = append(got, a) })
		if _, err := io.ReadFull(b, make([]byte, len(tt.body)-1)); err != nil {
			t.Fatal(err)
		}
		_ = b.Close()
		_ = b.Close()
		if len(got) != 1 || got[0] != tt.want {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// TestBodyRunningTotals reads a chat stream of a server that sends the
// running totals in each chunk. The last numbers count, and the answer is
// complete only at its end.
func TestBodyRunningTotals(t *testing.T) {
	last := `data: {"model":"test-chat","choices":[ ],"usage":{"prompt_tokens":100,"completion_tokens":500}}` + "\n\n"
	for _, tt := range []struct {
		name, body, rest string
		want             Answer
	}{
		{"mark at the end", runningStream(50), "data: [DONE]\n\n", Answer{"test-chat", Tokens{Input: 100, Output: 500}, true}},
		{"stopped", runningStream(3), "", Answer{"test-chat", Tokens{Input: 100, Output: 30}, false}},
		{"stopped after a chunk with only numbers", runningStream(3) + last, "", Answer{"test-chat", Tokens{Input: 100, Output: 500}, true}},
		{"stopped after more text", last + runningStream(3), "", Answer{"test-chat", Tokens{Input: 100, Output: 30}, false}},
	} {
		var got []Answer
		b := NewBody(io.NopCloser(io.MultiReader(strings.NewReader(tt.body), strings.NewReader(tt.rest))), Endpoint{Format: FormatOpenAI}, true, func(a Answer) { got = append(got, a) })
		if _, err := io.ReadFull(b, make([]byte, len(tt.body))); err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Errorf("%s: the answer %+v came before the end", tt.name, got)
		}
		if _, err := io.ReadFull(b, make([]byte, len(tt.rest))); err != nil {
			t.Fatal(err)
		}
		if tt.rest != "" && len(got) != 1 {
			t.Errorf("%s: the answer did not come with the mark at the end", tt.name)
		}
		_ = b.Close()
		if len(got) != 1 || got[0] != tt.want {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestBodyKeepsTheBytes(t *testing.T) {
	var got []Answer
	done := func(a Answer) { got = append(got, a) }
	b := NewBody(io.NopCloser(strings.NewReader(responsesStream)), Endpoint{Format: FormatOpenAI}, true, done)
	if data, err := io.ReadAll(b); err != nil || string(data) != responsesStream {
		t.Errorf("the body changed: %v", err)
	}
	_ = b.Close()
	b = NewBody(io.NopCloser(strings.NewReader("\x1f\x8b gzip")), Endpoint{Format: FormatOpenAI}, false, done)
	_, _ = io.ReadAll(b)
	if len(got) != 2 || !got[0].Complete || got[1] != (Answer{}) {
		t.Errorf("answers: %+v", got)
	}
}

// wsFrame makes one frame of a WebSocket.
func wsFrame(first byte, mask bool, payload string) string {
	b := []byte{first}
	m := byte(0)
	if mask {
		m = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		b = append(b, m|byte(n))
	case n < 1<<16:
		b = binary.BigEndian.AppendUint16(append(b, m|126), uint16(n))
	default:
		b = binary.BigEndian.AppendUint64(append(b, m|127), uint64(n))
	}
	p := []byte(payload)
	if mask {
		key := [4]byte{1, 2, 3, 4}
		b = append(b, key[:]...)
		for i := range p {
			p[i] ^= key[i&3]
		}
	}
	return string(append(b, p...))
}

const socketDone = `{"type":"response.completed","response":{"model":"test-mini","usage":{"input_tokens":%d,"output_tokens":2}}}`

func TestSocket(t *testing.T) {
	long := `{"type":"response.output_text.delta","delta":"` + strings.Repeat("x", 70000) + `"}`
	first := fmt.Sprintf(socketDone, 10)
	stream := wsFrame(0x81, false, `{"type":"response.created","response":{"model":"test-mini","usage":null}}`) +
		wsFrame(0x81, false, long) +
		wsFrame(0x01, false, first[:30]) + wsFrame(0x89, false, "ping") + wsFrame(0x80, false, first[30:]) +
		wsFrame(0x82, false, fmt.Sprintf(socketDone, 77)) + // a binary message
		wsFrame(0x81, true, fmt.Sprintf(socketDone, 20)+strings.Repeat(" ", 200)) +
		wsFrame(0x88, false, "")
	for _, size := range []int{1, 3, 1000, len(stream)} {
		var got []string
		f := newFrames(FormatOpenAI, func(a Answer) { got = append(got, fmt.Sprint(a)) })
		for b := []byte(stream); len(b) > 0; {
			n := min(size, len(b))
			f.write(b[:n])
			b = b[n:]
		}
		want := fmt.Sprint([]string{fmt.Sprint(Answer{"test-mini", Tokens{Input: 10, Output: 2}, true}), fmt.Sprint(Answer{"test-mini", Tokens{Input: 20, Output: 2}, true})})
		if fmt.Sprint(got) != want {
			t.Errorf("pieces of %d bytes: got %v, want %v", size, got, want)
		}
	}
}

// fakeSocket is a WebSocket connection that sends data and then fails with
// err. With no err, it waits until Close.
type fakeSocket struct {
	io.Reader
	err    error
	closed chan struct{}
}

func (s *fakeSocket) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	if err == nil {
		return n, nil
	}
	if s.err == nil {
		<-s.closed
		return 0, io.ErrClosedPipe
	}
	return n, s.err
}

func (s *fakeSocket) Write(p []byte) (int, error) { return len(p), nil }
func (s *fakeSocket) Close() error                { close(s.closed); return nil }

// TestSocketEndsEarly tells that an answer that did not end counts one time
// as an answer that is not complete.
func TestSocketEndsEarly(t *testing.T) {
	created := wsFrame(0x81, false, `{"type":"response.created","response":{"model":"test-mini","usage":null}}`)
	delta := wsFrame(0x81, false, `{"type":"response.output_text.delta","delta":"a"}`)
	done := wsFrame(0x81, false, fmt.Sprintf(socketDone, 10))
	stopped := Answer{Model: "test-mini"}
	complete := Answer{"test-mini", Tokens{Input: 10, Output: 2}, true}
	for _, tt := range []struct {
		name, stream string
		err          error
		want         []Answer
	}{
		{"closed in the first answer", created + delta, nil, []Answer{stopped}},
		{"closed in the second answer", created + delta + done + created, nil, []Answer{complete, stopped}},
		{"closed after an answer", created + done, nil, []Answer{complete}},
		{"closed with no answer", wsFrame(0x81, false, `{"type":"codex.rate_limits"}`), nil, nil},
		{"the server is gone", created + delta, io.ErrUnexpectedEOF, []Answer{stopped}},
		{"a new answer in the same connection", created + delta + created + done, nil, []Answer{stopped, complete}},
	} {
		var got []Answer
		s := NewSocket(&fakeSocket{Reader: strings.NewReader(tt.stream), err: tt.err, closed: make(chan struct{})}, Endpoint{Format: FormatOpenAI},
			func(a Answer) { got = append(got, a) }, func() error { return nil })
		if _, err := io.ReadFull(s, make([]byte, len(tt.stream))); err != nil {
			t.Fatal(err)
		}
		read := make(chan struct{})
		go func() {
			defer close(read)
			_, _ = s.Read(make([]byte, 10))
		}()
		if tt.err != nil {
			<-read
			if len(got) != len(tt.want) {
				t.Errorf("%s: %d answers before Close, want %d", tt.name, len(got), len(tt.want))
			}
		}
		_ = s.Close()
		<-read
		if fmt.Sprint(got) != fmt.Sprint(tt.want) {
			t.Errorf("%s: got %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestDetect(t *testing.T) {
	bearer := func(v string) http.Header { return http.Header{"Authorization": {"Bearer " + v}} }
	for _, tt := range []struct {
		host, method, path string
		header             http.Header
		want               string // provider, format, model, billing; or empty
	}{
		{"api.anthropic.com", "POST", "/v1/messages", http.Header{"X-Api-Key": {"sk-ant-api03-x"}}, "anthropic 1  api"},
		{"api.anthropic.com", "POST", "/v1/messages", bearer("sk-ant-oat01-x"), "anthropic 1  subscription"},
		{"api.anthropic.com", "POST", "/v1/messages/count_tokens", nil, ""},
		{"api.anthropic.com", "GET", "/v1/messages", nil, ""},
		{"api.openai.com", "POST", "/v1/responses", bearer("sk-x"), "openai 2  api"},
		{"api.openai.com", "GET", "/v1/responses", bearer("sk-x"), "openai 2  api"},
		{"api.openai.com", "POST", "/v1/embeddings", nil, ""},
		{"chatgpt.com", "POST", "/backend-api/codex/responses", bearer("x"), "openai 2  subscription"},
		{"chatgpt.com", "POST", "/backend-api/codex/responses/compact", bearer("x"), "openai 2  subscription"},
		{"generativelanguage.googleapis.com", "POST", "/v1beta/models/test-pro:streamGenerateContent", nil, "google 3 test-pro api"},
		{"generativelanguage.googleapis.com", "POST", "/v1beta/models/test-pro:countTokens", nil, ""},
		{"cloudcode-pa.googleapis.com", "POST", "/v1internal:streamGenerateContent", nil, "google 3  subscription"},
		{"us-east5-aiplatform.googleapis.com", "POST", "/v1/projects/p/locations/l/publishers/anthropic/models/test-large@1:streamRawPredict", nil, "google 1 test-large@1 api"},
		{"api.individual.githubcopilot.com", "POST", "/chat/completions", nil, "copilot 2  subscription"},
		{"bedrock-runtime.us-east-1.amazonaws.com", "POST", "/model/x/invoke-with-response-stream", nil, "aws 0  api"},
		{"s3.us-east-1.amazonaws.com", "POST", "/", nil, ""},
		{"evil-api.anthropic.com.example.com", "POST", "/v1/messages", nil, "other 1  api"},
		{"example.com", "POST", "/index", nil, ""},
	} {
		got := ""
		if e, ok := Detect(tt.host, tt.method, tt.path); ok {
			got = fmt.Sprintf("%s %d %s %s", e.Provider, e.Format, e.Model, e.Billing(tt.header))
		}
		if got != tt.want {
			t.Errorf("%s %s%s: got %q, want %q", tt.method, tt.host, tt.path, got, tt.want)
		}
	}
}

func FuzzReader(f *testing.F) {
	for _, a := range answers {
		f.Add(uint8(a.format), []byte(a.body))
	}
	f.Add(uint8(FormatOpenAI), []byte(wsFrame(0x81, false, fmt.Sprintf(socketDone, 1))))
	f.Fuzz(func(t *testing.T, format uint8, body []byte) {
		ft := Format(format%3) + FormatAnthropic
		whole, bytes := newReader(ft), newReader(ft)
		whole.write(body)
		for i := range body {
			bytes.write(body[i : i+1])
		}
		a := whole.answer(true)
		if b := bytes.answer(true); a != b {
			t.Fatalf("one piece gives %+v, single bytes give %+v", a, b)
		}
		if a.Model != cleanModel(a.Model) || a.Tokens.Total() < 0 || a.Tokens.Reasoning > a.Tokens.Output || a.Tokens.CacheWrite1h > a.Tokens.CacheWrite {
			t.Fatalf("bad answer %+v", a)
		}
		ws := newFrames(ft, func(Answer) {})
		ws.write(body)
	})
}
