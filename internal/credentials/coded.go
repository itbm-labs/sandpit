package credentials

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/klauspost/compress/flate"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zlib"
	"github.com/klauspost/compress/zstd"
)

// Limits of a compressed response body. A small body can decode to a very
// large one. The gateway never holds a decoded body in memory, so these
// limits bound the time that it uses for one body.
var (
	// decodeBase and decodeRatio limit the decoded size: decodeBase bytes,
	// and decodeRatio bytes for each compressed byte. Tests change them.
	decodeBase  int64 = 256 << 20
	decodeRatio int64 = 250
)

const (
	// maxZstdWindow is the largest window of a zstd body, which the
	// decoder holds in memory. RFC 9659 sets this limit for the content
	// coding.
	maxZstdWindow = 8 << 20
	// maxHeldBody limits the compressed bytes that scanBody keeps back.
	maxHeldBody = 4 << 20
)

// ScrubError is the error of a response that the gateway cannot check for
// secret values. The text has no secret value. It can quote a header of the
// server.
type ScrubError struct{ msg string }

func (e *ScrubError) Error() string { return e.msg }

var (
	errScrubPart = &ScrubError{"The server sent a part of a compressed body, also for a request with \"Accept-Encoding: identity\". " +
		"The gateway cannot check a part for secret values, so it did not send the body. Get the full file, with no Range header."}
	errScrubBomb = &ScrubError{"The compressed body is too large when the gateway decodes it to check it for secret values, " +
		"so the gateway ended the response."}
	errScrubInvalid = &ScrubError{"The gateway cannot decode the compressed body to check it for secret values, so it ended the response."}
	errScrubFound   = &ScrubError{fmt.Sprintf("The compressed body has a secret value of the sandbox. "+
		"The gateway removes a value only from a compressed body of at most %d KiB or of an unknown length, so it ended the response.", maxReplaceBuffer>>10)}
)

// codec is a content coding that the gateway can decode and encode.
type codec struct {
	// is tells if a body that starts with b has this coding. b has at
	// most 4 bytes.
	is     func(b []byte) bool
	reader func(tapReader) (io.ReadCloser, error)
	writer func(io.Writer) (flushWriter, error)
}

// tapReader is the source of a decoder. A decoder of a source with ReadByte
// takes only the bytes that it needs.
type tapReader interface {
	io.Reader
	io.ByteReader
}

type flushWriter interface {
	io.WriteCloser
	Flush() error
}

var (
	gzipCodec = codec{
		is: func(b []byte) bool { return len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b },
		reader: func(r tapReader) (io.ReadCloser, error) {
			return gzip.NewReader(r)
		},
		writer: func(w io.Writer) (flushWriter, error) { return gzip.NewWriterLevel(w, gzip.BestSpeed) },
	}
	zlibCodec = codec{
		is: func(b []byte) bool {
			return len(b) >= 2 && b[0]&0x0f == 8 && (uint16(b[0])<<8|uint16(b[1]))%31 == 0
		},
		reader: func(r tapReader) (io.ReadCloser, error) { return zlib.NewReader(r) },
		writer: func(w io.Writer) (flushWriter, error) { return zlib.NewWriterLevel(w, zlib.BestSpeed) },
	}
	// flateCodec is "deflate" with no zlib header, which some servers send.
	flateCodec = codec{
		is:     func(b []byte) bool { return len(b) > 0 },
		reader: func(r tapReader) (io.ReadCloser, error) { return flate.NewReader(r), nil },
		writer: func(w io.Writer) (flushWriter, error) { return flate.NewWriter(w, flate.BestSpeed) },
	}
	zstdCodec = codec{
		// A body can also start with a frame that a decoder skips (RFC 8878,
		// section 3.1.2). The text does not have the data of such a frame, so
		// the users of this codec must check the compressed bytes too, or
		// give the text only.
		is: func(b []byte) bool {
			return bytes.Equal(b, []byte{0x28, 0xb5, 0x2f, 0xfd}) || len(b) == 4 && b[0]&0xf0 == 0x50 && bytes.Equal(b[1:], []byte{0x2a, 0x4d, 0x18})
		},
		reader: func(r tapReader) (io.ReadCloser, error) {
			d, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true),
				zstd.WithDecoderMaxWindow(maxZstdWindow), zstd.WithDecoderMaxMemory(maxZstdWindow))
			if err != nil {
				return nil, err
			}
			return d.IOReadCloser(), nil
		},
		writer: func(w io.Writer) (flushWriter, error) {
			return zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1))
		},
	}
)

// codings maps a content coding to its codecs. The start of the body
// selects one of them. A body that starts as none of them is not coded:
// some servers name a coding for a body that has none.
var codings = map[string][]codec{
	"gzip":    {gzipCodec},
	"x-gzip":  {gzipCodec},
	"deflate": {zlibCodec, flateCodec},
	"zstd":    {zstdCodec},
}

// bodyCodings returns the codecs of the one content coding of h.
func bodyCodings(h http.Header) ([]codec, error) {
	var names []string
	for _, v := range h.Values("Content-Encoding") {
		for _, c := range strings.Split(v, ",") {
			if c = strings.ToLower(strings.TrimSpace(c)); c != "" && c != "identity" {
				names = append(names, c)
			}
		}
	}
	if len(names) == 1 {
		if cs := codings[names[0]]; cs != nil {
			return cs, nil
		}
	}
	name := strings.Join(names, ", ")
	if len(name) > 100 {
		name = name[:100] + "..."
	}
	return nil, &ScrubError{fmt.Sprintf("The server sent the body with the content coding %q, also for a request with \"Accept-Encoding: identity\". "+
		"The gateway cannot check this coding for secret values, so it did not send the body.", name)}
}

// ScrubHost removes the real values of all bindings from the answer of a
// host, as ScrubResponse does. bound tells that the gateway writes values
// into the requests to the host, so that its answers can have them. The
// gateway asks such a host for a body with no content coding.
//
//   - For a bound host, a body with a known length of up to 1 MiB gets the
//     exact new length. A longer body gets an unknown length when a
//     placeholder has another length than its value. When the server sends a
//     compressed body, ScrubHost checks the decoded body. A body with no
//     value goes to the guest with no change, so that a downloaded file
//     keeps its bytes. A value in a compressed body becomes its placeholder,
//     and the body is compressed again. The gateway does not keep a long
//     body of a known length in memory: when it finds a value there, the
//     body ends with a *ScrubError. A coding that the gateway cannot decode,
//     and a part of a compressed body (a Range request), give a *ScrubError.
//   - For another host, the body keeps a known length: what replaces a
//     value has the length of the value. A compressed body does not change.
//
// With an error, ScrubHost has closed the body, and the caller must not use
// the answer.
func (v *Values) ScrubHost(resp *http.Response, bound bool) error {
	if resp == nil || v == nil {
		return nil
	}
	if v.err != nil {
		failResponse(resp)
		return nil
	}
	v.sealResponse(resp)
	m, repl := v.scrubPairs()
	if m == nil {
		return nil
	}
	scrubHeader(resp.Header, m, repl)
	if resp.Body == nil || resp.Body == http.NoBody {
		scrubHeader(resp.Trailer, m, repl)
		return nil
	}
	if resp.StatusCode == http.StatusSwitchingProtocols {
		return nil // See scrubResponse.
	}
	if !identityBody(resp.Header) {
		if !bound {
			scrubTrailerAtEOF(resp, m, repl, nil)
			return nil
		}
		if err := v.scrubCoded(resp, m, repl); err != nil {
			closeResponse(resp)
			return err
		}
		return nil
	}
	switch {
	case sameLength(m, repl):
	case resp.ContentLength < 0:
	case !bound:
		scrubStream(resp, m, fillLength(m, repl))
		return nil
	case resp.ContentLength <= maxReplaceBuffer:
		if raw, ok := v.bufferBody(resp); ok {
			setBody(resp, replaceAllBytes(raw, m, repl))
			scrubTrailerAtEOF(resp, m, repl, nil)
			return nil
		}
	}
	scrubStream(resp, m, repl)
	return nil
}

// sameLength tells if each replacement has the length of its value.
func sameLength(m *matcher, repl [][]byte) bool {
	for i, p := range m.pats {
		if len(p) != len(repl[i]) {
			return false
		}
	}
	return true
}

// fillLength returns the replacements with the length of the values: a
// longer one is cut, and a shorter one gets "*" at its end.
func fillLength(m *matcher, repl [][]byte) [][]byte {
	out := make([][]byte, len(repl))
	for i, p := range m.pats {
		b := bytes.Repeat([]byte("*"), len(p))
		copy(b, repl[i])
		out[i] = b
	}
	return out
}

// bufferBody reads a body of a known length into memory. It returns false,
// with resp still ready to read, when the sandbox has no room for the body
// (see replaceBuffered) or when the body does not have its length. The
// memory counts in the limit of the sandbox until the body is closed.
func (v *Values) bufferBody(resp *http.Response) ([]byte, bool) {
	n := resp.ContentLength
	room := v.replace.take(v.sandbox, n)
	if room < n {
		v.replace.give(v.sandbox, room)
		return nil, false
	}
	body := resp.Body
	resp.Body = &releaseBody{ReadCloser: body, release: func() { v.replace.give(v.sandbox, room) }}
	raw := make([]byte, n)
	got, err := io.ReadFull(body, raw)
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		resp.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(raw[:got]), failReader{err}), Closer: resp.Body}
		return nil, false
	}
	return raw, true
}

type failReader struct{ err error }

func (r failReader) Read([]byte) (int, error) { return 0, r.err }

// setBody gives resp the body b, with its exact length.
func setBody(resp *http.Response, b []byte) {
	// The end of the source fills the trailer.
	rest := resp.Body
	resp.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(b), rest), Closer: rest}
	resp.ContentLength = int64(len(b))
	if resp.Header.Get("Content-Length") != "" {
		resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
	}
}

// scrubCoded scrubs a compressed body of a bound host. See ScrubHost.
func (v *Values) scrubCoded(resp *http.Response, m *matcher, repl [][]byte) error {
	cs, err := bodyCodings(resp.Header)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusPartialContent || resp.Header.Get("Content-Range") != "" {
		return errScrubPart
	}
	n := resp.ContentLength
	if n >= 0 && n <= maxReplaceBuffer {
		raw, ok := v.bufferBody(resp)
		if ok {
			c := selectCodec(cs, raw)
			if c == nil {
				setBody(resp, replaceAllBytes(raw, m, repl))
				scrubTrailerAtEOF(resp, m, repl, nil)
				return nil
			}
			recode, err := mustRecode(*c, raw, m)
			if err != nil {
				return err
			}
			setBody(resp, raw)
			if !recode {
				scrubTrailerAtEOF(resp, m, repl, nil)
				return nil
			}
			n = -1
		}
	}
	atEOF := func() error {
		scrubHeader(resp.Trailer, m, repl)
		return nil
	}
	src := bufio.NewReaderSize(resp.Body, readSize)
	if n >= 0 {
		resp.Body = readCloser{Reader: &scanBody{src: src, cs: cs, m: m, repl: fillLength(m, repl), atEOF: atEOF}, Closer: resp.Body}
		return nil
	}
	resp.Body = readCloser{Reader: &recodeBody{src: src, cs: cs, m: m, repl: repl, atEOF: atEOF}, Closer: resp.Body}
	unknownLength(resp)
	// The bytes of the body are not the bytes of the server. A strong
	// validator would let a client join them with a part of the other body.
	if e := resp.Header.Get("Etag"); e != "" && !strings.HasPrefix(e, "W/") {
		resp.Header.Set("Etag", "W/"+e)
	}
	for _, k := range []string{"Accept-Ranges", "Content-Md5", "Digest", "Content-Digest"} {
		resp.Header.Del(k)
	}
	return nil
}

// unknownLength removes the length of the body of resp.
func unknownLength(resp *http.Response) {
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	if resp.ProtoMajor == 1 && resp.ProtoMinor >= 1 {
		resp.TransferEncoding = []string{"chunked"}
	}
}

// selectCodec returns the codec of a body that starts with b, or nil when
// the body is not coded.
func selectCodec(cs []codec, b []byte) *codec {
	b = b[:min(len(b), 4)]
	for i := range cs {
		if cs[i].is(b) {
			return &cs[i]
		}
	}
	return nil
}

// decoder decodes src with the limits of the decoded size. Its errors are
// the errors of the source and *ScrubError.
type decoder struct {
	src io.Reader
	dec io.ReadCloser
	// in and out count the compressed and the decoded bytes.
	in, out int64
	// held gets a copy of the compressed bytes when it is not nil.
	held *bytes.Buffer
	// srcErr is the error of the source, but io.EOF.
	srcErr error
	b1     [1]byte
}

func newDecoder(c codec, src io.Reader, held *bytes.Buffer) (*decoder, error) {
	d := &decoder{src: src, held: held}
	var err error
	if d.dec, err = c.reader((*decoderSource)(d)); err != nil {
		return nil, d.fail(err)
	}
	return d, nil
}

func (d *decoder) fail(err error) error {
	if d.srcErr != nil {
		return d.srcErr
	}
	return errScrubInvalid
}

func (d *decoder) Read(p []byte) (int, error) {
	n, err := d.dec.Read(p)
	d.out += int64(n)
	if d.out > decodeBase+decodeRatio*d.in {
		return 0, errScrubBomb
	}
	if err != nil && err != io.EOF {
		err = d.fail(err)
	}
	return n, err
}

func (d *decoder) Close() error { return d.dec.Close() }

// decoderSource is the source that the codec of a decoder reads.
type decoderSource decoder

// tooMuch tells if one read of the decoder took more compressed data than a
// text of the size of scanBody.buf can need. A decoder reads data with no
// text, such as a frame that zstd skips, to its end in one read, and
// scanBody.step cannot check its limit before that.
func (s *decoderSource) tooMuch() bool {
	if s.held == nil || s.held.Len() <= 2*maxHeldBody {
		return false
	}
	s.srcErr = errScrubBomb
	return true
}

func (s *decoderSource) Read(p []byte) (int, error) {
	if s.tooMuch() {
		return 0, s.srcErr
	}
	n, err := s.src.Read(p)
	s.in += int64(n)
	if s.held != nil {
		s.held.Write(p[:n])
	}
	if err != nil && err != io.EOF {
		s.srcErr = err
	}
	return n, err
}

func (s *decoderSource) ReadByte() (byte, error) {
	if s.tooMuch() {
		return 0, s.srcErr
	}
	if br, ok := s.src.(io.ByteReader); ok {
		b, err := br.ReadByte()
		if err != nil {
			if err != io.EOF {
				s.srcErr = err
			}
			return 0, err
		}
		s.in++
		if s.held != nil {
			s.held.WriteByte(b)
		}
		return b, nil
	}
	_, err := io.ReadFull(s, s.b1[:])
	return s.b1[0], err
}

// mustRecode tells if the body raw cannot go to the guest as it is, because
// its text has a pattern of m or because it has data that is not in its text.
// A client can read this data: the bytes after the end of the text, the
// comment of gzip and the frames that zstd skips. recodeBody writes the text
// only.
func mustRecode(c codec, raw []byte, m *matcher) (bool, error) {
	src := bytes.NewReader(raw)
	d, err := newDecoder(c, src, nil)
	if err != nil {
		return false, err
	}
	defer d.Close()
	if found, err := hasPattern(d, m); found || err != nil {
		return found, err
	}
	if src.Len() > 0 {
		return true, nil
	}
	return hasPattern(bytes.NewReader(raw), m)
}

// hasPattern tells if the data of r has a pattern of m.
func hasPattern(r io.Reader, m *matcher) (bool, error) {
	_, err := io.Copy(io.Discard, struct{ io.Reader }{refusePatterns(r, m)})
	if errors.Is(err, errScrubFound) {
		return true, nil
	}
	return false, err
}

// refusePatterns gives the data of r up to the first pattern of m. It then
// ends with errScrubFound.
func refusePatterns(r io.Reader, m *matcher) io.Reader {
	return newStream(r, m, func(int) ([]byte, error) { return nil, errScrubFound })
}

// recodeBody decodes a body, replaces the patterns of m and encodes the
// result with the same coding. It writes each part that the server sends
// at once, so that an event stream still works.
type recodeBody struct {
	src   *bufio.Reader
	cs    []codec
	m     *matcher
	repl  [][]byte
	atEOF func() error

	text io.Reader   // the scrubbed text, nil before the first read
	dec  *decoder    // nil when the body is not coded
	enc  flushWriter // nil when the body is not coded
	out  bytes.Buffer
	buf  []byte
	err  error
}

func (b *recodeBody) start() error {
	head, err := b.src.Peek(4)
	if err != nil && err != io.EOF {
		return err
	}
	c := selectCodec(b.cs, head)
	var src io.Reader = b.src
	if c != nil {
		if b.dec, err = newDecoder(*c, b.src, nil); err != nil {
			return err
		}
		if b.enc, err = c.writer(&b.out); err != nil {
			return err
		}
		src = b.dec
	}
	st := newStream(src, b.m, func(i int) ([]byte, error) { return b.repl[i], nil })
	st.atEOF = b.atEOF
	b.text = st
	b.buf = make([]byte, readSize)
	return nil
}

func (b *recodeBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for b.out.Len() == 0 {
		if b.err != nil {
			return 0, b.err
		}
		b.err = b.step()
		if b.err != nil && b.dec != nil {
			_ = b.dec.Close()
		}
	}
	return b.out.Read(p)
}

func (b *recodeBody) step() error {
	if b.text == nil {
		if err := b.start(); err != nil {
			return err
		}
	}
	n, err := b.text.Read(b.buf)
	if b.enc == nil {
		b.out.Write(b.buf[:n])
		return err
	}
	if n > 0 {
		if _, werr := b.enc.Write(b.buf[:n]); werr != nil {
			return werr
		}
		if werr := b.enc.Flush(); werr != nil {
			return werr
		}
	}
	if err == io.EOF {
		if cerr := b.enc.Close(); cerr != nil {
			return cerr
		}
	}
	return err
}

// scanBody gives the bytes of a compressed body with no change. It keeps
// them back until it has decoded them and found no pattern of m, in the text
// and in the compressed bytes (see mustRecode). When it finds one, it ends
// the body with errScrubFound.
type scanBody struct {
	src   *bufio.Reader
	cs    []codec
	m     *matcher
	repl  [][]byte // for a body that is not coded, with the same lengths
	atEOF func() error

	plain io.Reader // the body when it is not coded
	dec   *decoder
	// held are the compressed bytes that the scan did not release, and
	// ready are the bytes for the reader.
	held, ready bytes.Buffer
	// tail is decoded text that can be the start of a pattern.
	tail []byte
	buf  []byte
	err  error
}

func (b *scanBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.plain != nil {
		return b.plain.Read(p)
	}
	for b.ready.Len() == 0 {
		if b.err != nil {
			return 0, b.err
		}
		b.err = b.step()
		if b.plain != nil {
			return b.plain.Read(p)
		}
		if b.err != nil && b.dec != nil {
			_ = b.dec.Close()
		}
	}
	return b.ready.Read(p)
}

func (b *scanBody) step() error {
	if b.dec == nil {
		head, err := b.src.Peek(4)
		if err != nil && err != io.EOF {
			return err
		}
		c := selectCodec(b.cs, head)
		if c == nil {
			st := newStream(b.src, b.m, func(i int) ([]byte, error) { return b.repl[i], nil })
			st.atEOF = b.atEOF
			b.plain = st
			return nil
		}
		b.src = bufio.NewReaderSize(refusePatterns(b.src, b.m), readSize)
		if b.dec, err = newDecoder(*c, b.src, &b.held); err != nil {
			return err
		}
		// Larger than a block of each coding, so that a short read tells
		// that the decoder has no more decoded text.
		b.buf = make([]byte, 256<<10)
	}
	n, err := b.dec.Read(b.buf)
	if err != nil && err != io.EOF {
		return err
	}
	eof := err == io.EOF
	b.tail = append(b.tail, b.buf[:n]...)
	i := 0
	for i < len(b.tail) {
		idx, wait := b.m.at(b.tail, i, eof)
		if idx >= 0 {
			return errScrubFound
		}
		if wait {
			break
		}
		i++
	}
	b.tail = b.tail[:copy(b.tail, b.tail[i:])]
	if eof {
		if _, err := b.src.ReadByte(); err != io.EOF {
			if err == nil {
				// Data after the end of the compressed body.
				err = errScrubInvalid
			}
			return err
		}
		_, _ = b.held.WriteTo(&b.ready)
		if err := b.atEOF(); err != nil {
			return err
		}
		return io.EOF
	}
	if len(b.tail) == 0 && n < len(b.buf) {
		_, _ = b.held.WriteTo(&b.ready)
	}
	if b.held.Len() > maxHeldBody {
		return errScrubBomb
	}
	return nil
}

// DecodeResponse decodes a compressed body of an answer that the gateway
// itself reads, for example the answer of a token endpoint. It asks for a
// body with no content coding, but some servers compress the body also
// then. A coding that the gateway cannot decode does not change. The
// decoded body has the size limits of ScrubHost.
func DecodeResponse(resp *http.Response) {
	if resp == nil || resp.Body == nil || resp.Body == http.NoBody || identityBody(resp.Header) {
		return
	}
	cs, err := bodyCodings(resp.Header)
	if err != nil || resp.StatusCode == http.StatusPartialContent {
		return
	}
	resp.Header.Del("Content-Encoding")
	unknownLength(resp)
	resp.Body = readCloser{Reader: &decodeBody{src: bufio.NewReader(resp.Body), cs: cs}, Closer: resp.Body}
}

// decodeBody is the body of DecodeResponse.
type decodeBody struct {
	src  *bufio.Reader
	cs   []codec
	text io.Reader
	err  error
}

func (b *decodeBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if b.text == nil {
		head, err := b.src.Peek(4)
		if err != nil && err != io.EOF {
			b.err = err
			return 0, err
		}
		b.text = b.src
		if c := selectCodec(b.cs, head); c != nil {
			d, err := newDecoder(*c, b.src, nil)
			if err != nil {
				b.err = err
				return 0, err
			}
			b.text = d
		}
	}
	n, err := b.text.Read(p)
	if err != nil {
		b.err = err
		if d, ok := b.text.(*decoder); ok {
			_ = d.Close()
		}
	}
	return n, err
}
