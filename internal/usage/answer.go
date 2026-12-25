package usage

import (
	"bytes"
	"strings"
)

// Tokens are the token counts of requests. Input has no cached tokens, and
// Output includes Reasoning, so Total is the sum of the other four.
type Tokens struct {
	// Input are the tokens of the prompt that did not come from the cache
	// and did not go to it.
	Input int64 `json:"input"`
	// Output are the tokens that the model wrote, with its reasoning.
	Output int64 `json:"output"`
	// CacheRead and CacheWrite are the tokens of the prompt that came from
	// the cache of the provider, and that went to it.
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
	// CacheWrite1h is the part of CacheWrite with the long cache time, which
	// has another price.
	CacheWrite1h int64 `json:"cache_write_1h,omitempty"`
	// Reasoning is the part of Output that the user does not see.
	Reasoning int64 `json:"reasoning,omitempty"`
}

// Total returns the number of all tokens.
func (t Tokens) Total() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// Add adds o to t.
func (t *Tokens) Add(o Tokens) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
	t.CacheWrite1h += o.CacheWrite1h
	t.Reasoning += o.Reasoning
}

// Answer is what one answer of a model API tells about its tokens.
type Answer struct {
	// Model is the model that answered, or empty. It is clean (see
	// cleanModel).
	Model  string
	Tokens Tokens
	// Complete tells that the answer had its last numbers. It is false for
	// an answer with no numbers, and for a stream that ended too early.
	Complete bool
}

// normalise gives the numbers of an answer the same meaning for all
// formats.
func normalise(f Format, n [numFields]int64) Tokens {
	t := Tokens{
		Input: n[fieldInput], Output: n[fieldOutput], Reasoning: n[fieldReasoning],
		CacheRead: n[fieldCacheRead], CacheWrite: n[fieldCacheWrite], CacheWrite1h: n[fieldCacheWrite1h],
	}
	switch f {
	case FormatOpenAI:
		// input_tokens includes the cached tokens.
		t.Input = max(t.Input-t.CacheRead-t.CacheWrite, 0)
	case FormatGemini:
		// promptTokenCount includes the cached tokens, and
		// candidatesTokenCount has no thoughts.
		t.Input = max(t.Input+n[fieldToolInput]-t.CacheRead, 0)
		t.Output += t.Reasoning
	}
	t.CacheWrite1h = min(t.CacheWrite1h, t.CacheWrite)
	t.Reasoning = min(t.Reasoning, t.Output)
	return t
}

// maxModel is the longest name of a model.
const maxModel = 100

// cleanModel returns the name of a model, or "" for a text that is not one.
// The name comes from the network, and the store and the terminals of the
// user get it, so only the characters of real names are good.
func cleanModel(s string) string {
	s = strings.TrimPrefix(s, "models/")
	if s == "" || len(s) > maxModel {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case i > 0 && strings.IndexByte("-._:/@+", c) >= 0:
		default:
			return ""
		}
	}
	return s
}

// reader finds the token numbers in the body of an answer. The body is one
// JSON value, or a stream of server-sent events. It looks at each byte one
// time and keeps no text, so it adds no delay and needs no memory for a
// long answer.
type reader struct {
	format Format
	kind   bodyKind
	scan   scanner
	sse    sseState
	// final tells that the last event of a stream came.
	final bool
	// numbers tells that the answer had at least one number.
	numbers bool
	// onFinal, when set, gets the numbers of each answer at its last event:
	// a WebSocket carries more than one answer.
	onFinal func(Answer)
}

type bodyKind uint8

const (
	bodyUnknown bodyKind = iota
	bodyJSON
	bodyEvents
)

func newReader(f Format) *reader {
	r := &reader{format: f}
	r.scan.clear()
	return r
}

// write reads more bytes of the body.
func (r *reader) write(b []byte) {
	if r.kind == bodyUnknown {
		i := 0
		for i < len(b) && (isSpace(b[i]) || b[i] == 0xef || b[i] == 0xbb || b[i] == 0xbf) {
			i++ // also a byte order mark
		}
		if b = b[i:]; len(b) == 0 {
			return
		}
		// The type of the body in the header is sometimes wrong or missing.
		r.kind = bodyEvents
		if b[0] == '{' || b[0] == '[' {
			r.kind = bodyJSON
		}
	}
	if r.kind == bodyJSON {
		r.scan.write(b)
		return
	}
	r.events(b)
}

// sseState is the place in a stream of server-sent events.
type sseState struct {
	field [5]byte // the start of the line
	n     int
	place uint8 // see the constants below
	cr    bool  // the last byte was a carriage return
	data  bool  // the event has data
}

const (
	sseStart  uint8 = iota // in the name of the field
	sseData                // in the value of a data field
	sseIgnore              // in another field
)

func (r *reader) events(b []byte) {
	s := &r.sse
	for len(b) > 0 {
		if s.cr {
			s.cr = false
			if b[0] == '\n' {
				b = b[1:]
				continue
			}
		}
		if s.place == sseStart {
			c := b[0]
			switch {
			case c == '\n' || c == '\r':
				if s.n == 0 {
					r.endEvent()
				}
				r.newLine(c)
			case c == ':':
				s.place = sseIgnore
				if s.n == 4 && string(s.field[:4]) == "data" {
					s.place = sseData
					if s.data {
						r.scan.write([]byte{'\n'}) // one more line of the event
					}
					s.data = true
				}
			case s.n == len(s.field):
				s.place = sseIgnore
			default:
				s.field[s.n] = c
				s.n++
			}
			b = b[1:]
			continue
		}
		i := bytes.IndexAny(b, "\r\n")
		line := b
		if i >= 0 {
			line = b[:i]
		}
		if s.place == sseData {
			r.scan.write(line)
		}
		if i < 0 {
			return
		}
		r.newLine(b[i])
		b = b[i+1:]
	}
}

func (r *reader) newLine(c byte) {
	r.sse.n, r.sse.place, r.sse.cr = 0, sseStart, c == '\r'
}

// endEvent ends an event of a stream or a message of a WebSocket.
func (r *reader) endEvent() {
	if !r.sse.data {
		return
	}
	r.sse.data = false
	r.numbers = r.numbers || r.scan.usage
	switch r.scan.typ {
	case "message_stop", "response.completed", "response.incomplete", "response.failed":
		r.final = true
	case "":
		// A chunk of a chat completion has its numbers only at the end. A
		// Gemini answer has numbers in each event, so only the end of the
		// stream is the end.
		if r.format == FormatOpenAI && r.scan.usage {
			r.final = true
		}
	}
	r.scan.reset()
	if r.final && r.onFinal != nil {
		r.onFinal(r.answer(false))
		r.scan.clear()
		r.final, r.numbers = false, false
	}
}

// ended tells that no more numbers come, also before the end of the body.
func (r *reader) ended() bool {
	return r.final || r.kind == bodyJSON && r.scan.usage && r.scan.state == scanIdle && r.scan.n == 0
}

// answer returns the numbers. end tells that the whole body came.
func (r *reader) answer(end bool) Answer {
	numbers := r.numbers || r.scan.usage
	a := Answer{Model: cleanModel(r.scan.model), Complete: numbers && (end || r.final)}
	if numbers {
		a.Tokens = normalise(r.format, r.scan.nums)
	}
	return a
}

// frames reads the messages of the server in a WebSocket connection with no
// extension, and gives each message to the reader as one event. The
// gateway removes the offer of compression from the request, so that it can
// read them.
type frames struct {
	r      *reader
	head   [14]byte
	headN  int
	need   int
	left   uint64 // the bytes of the payload that did not come yet
	inBody bool
	text   bool // the message has text
	fin    bool // the frame is the last one of its message
	mask   [4]byte
	masked bool
	at     int
	bad    bool
}

func newFrames(f Format, onFinal func(Answer)) *frames {
	r := newReader(f)
	r.kind = bodyJSON
	r.onFinal = onFinal
	return &frames{r: r, need: 2}
}

func (w *frames) write(b []byte) {
	for len(b) > 0 && !w.bad {
		if !w.inBody {
			w.head[w.headN] = b[0]
			w.headN++
			b = b[1:]
			if w.headN < w.need {
				continue
			}
			w.header()
			continue
		}
		n := len(b)
		if uint64(n) > w.left {
			n = int(w.left)
		}
		w.payload(b[:n])
		w.left -= uint64(n)
		b = b[n:]
		if w.left == 0 {
			w.endFrame()
		}
	}
}

// header reads the header of a frame when all its bytes are there.
func (w *frames) header() {
	need := 2
	size := uint64(w.head[1] & 0x7f)
	switch size {
	case 126:
		need += 2
	case 127:
		need += 8
	}
	w.masked = w.head[1]&0x80 != 0
	if w.masked {
		need += 4
	}
	if w.headN < need {
		w.need = need
		return
	}
	at := 2
	if size >= 126 {
		n := 2
		if size == 127 {
			n = 8
		}
		size = 0
		for _, c := range w.head[2 : 2+n] {
			size = size<<8 | uint64(c)
		}
		at += n
	}
	if w.masked {
		copy(w.mask[:], w.head[at:at+4])
	}
	if w.head[0]&0x70 != 0 || size>>63 != 0 {
		w.bad = true // an extension, or not a WebSocket
		return
	}
	switch op := w.head[0] & 0x0f; {
	case op == 1:
		w.text = true
	case op == 0: // the next frame of the same message
	case op == 2:
		w.text = false
	default:
		// A control frame can be between the frames of a message. Read it
		// as an unfinished frame with no text.
		w.left, w.inBody, w.at = size, true, -1
		if size == 0 {
			w.endFrame()
		}
		return
	}
	w.fin = w.head[0]&0x80 != 0
	w.left, w.inBody, w.at = size, true, 0
	if size == 0 {
		w.endFrame()
	}
}

func (w *frames) payload(b []byte) {
	if w.at < 0 || !w.text {
		return
	}
	if !w.masked {
		w.r.scan.write(b)
		return
	}
	var buf [512]byte
	for len(b) > 0 {
		n := min(len(b), len(buf))
		for i, c := range b[:n] {
			buf[i] = c ^ w.mask[w.at&3]
			w.at++
		}
		w.r.scan.write(buf[:n])
		b = b[n:]
	}
}

func (w *frames) endFrame() {
	if w.at >= 0 && w.fin && w.text {
		w.r.sse.data = true
		w.r.endEvent()
	}
	w.headN, w.need, w.inBody = 0, 2, false
}
