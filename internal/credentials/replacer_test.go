package credentials

import (
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/iotest"
)

// refReplace is the reference: at each position, replace the longest old
// string that matches, else copy one byte.
func refReplace(in []byte, pairs map[string]string) []byte {
	var out []byte
	for i := 0; i < len(in); {
		best := ""
		for o := range pairs {
			if o != "" && len(o) > len(best) && bytes.HasPrefix(in[i:], []byte(o)) {
				best = o
			}
		}
		if best == "" {
			out = append(out, in[i])
			i++
			continue
		}
		out = append(out, pairs[best]...)
		i += len(best)
	}
	return out
}

// chunkReader returns the data in chunks of the given sizes.
type chunkReader struct {
	data  []byte
	sizes []int
	n     int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	size := 1
	if len(c.sizes) > 0 {
		size = c.sizes[c.n%len(c.sizes)]
		c.n++
	}
	size = max(0, min(size, len(p), len(c.data)))
	n := copy(p, c.data[:size])
	c.data = c.data[n:]
	return n, nil
}

// readAllChecked reads the replacer and checks the hold-back limit after
// each read.
func readAllChecked(t testing.TB, r io.Reader, bufSize int) ([]byte, error) {
	var out []byte
	buf := make([]byte, bufSize)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if s, ok := r.(*stream); ok && s.m != nil && len(s.pending) > s.m.maxLen-1 {
			t.Fatalf("stream keeps %d bytes back; the limit is %d", len(s.pending), s.m.maxLen-1)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

func TestReplacerTable(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		pairs map[string]string
		want  string
	}{
		{"none", "hello", nil, "hello"},
		{"empty input", "", map[string]string{"a": "b"}, ""},
		{"simple", "a secret here", map[string]string{"secret": "XX"}, "a XX here"},
		{"start and end", "secret mid secret", map[string]string{"secret": "S"}, "S mid S"},
		{"adjacent", "abab", map[string]string{"ab": "x"}, "xx"},
		{"longest wins", "abcd", map[string]string{"ab": "1", "abc": "2"}, "2d"},
		{"leftmost wins", "abcd", map[string]string{"bcd": "1", "ab": "2"}, "2cd"},
		{"overlap self", "aaaa", map[string]string{"aa": "b"}, "bb"},
		{"overlap self odd", "aaaaa", map[string]string{"aa": "b"}, "bba"},
		{"no rescan", "ab", map[string]string{"a": "ab", "b": "c"}, "abc"},
		{"partial at end", "xxsec", map[string]string{"secret": "S"}, "xxsec"},
		{"longer partial then shorter", "abcab", map[string]string{"abcd": "1", "ab": "2"}, "2c2"},
		{"empty old ignored", "abc", map[string]string{"": "x", "b": "y"}, "ayc"},
		{"to empty", "a-b-c", map[string]string{"-": ""}, "abc"},
		{"pattern longer than input", "ab", map[string]string{"abcdef": "x"}, "ab"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if ref := string(refReplace([]byte(tt.in), tt.pairs)); ref != tt.want {
				t.Fatalf("reference = %q, want %q", ref, tt.want)
			}
			for _, chunk := range []int{1, 2, 3, 7, 1 << 20} {
				r := NewReplacer(&chunkReader{data: []byte(tt.in), sizes: []int{chunk}}, tt.pairs)
				got, err := readAllChecked(t, r, 5)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != tt.want {
					t.Errorf("chunk %d: got %q, want %q", chunk, got, tt.want)
				}
			}
			m := newMatcher(keys(tt.pairs))
			var repl [][]byte
			if m != nil {
				for _, p := range m.pats {
					repl = append(repl, []byte(tt.pairs[string(p)]))
				}
			}
			if got := replaceAll(tt.in, m, repl); got != tt.want {
				t.Errorf("replaceAll = %q, want %q", got, tt.want)
			}
		})
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestReplacerRandom(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	alphabet := []byte("abc")
	randStr := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[rng.IntN(len(alphabet))]
		}
		return string(b)
	}
	for iter := range 3000 {
		pairs := map[string]string{}
		for range 1 + rng.IntN(4) {
			pairs[randStr(1+rng.IntN(5))] = randStr(rng.IntN(4))
		}
		in := []byte(randStr(rng.IntN(200)))
		want := refReplace(in, pairs)
		sizes := make([]int, 1+rng.IntN(5))
		for i := range sizes {
			sizes[i] = rng.IntN(9) // zero-size reads are included
		}
		sizes = append(sizes, 1)
		r := NewReplacer(&chunkReader{data: in, sizes: sizes}, pairs)
		got, err := readAllChecked(t, r, 1+rng.IntN(16))
		if err != nil {
			t.Fatalf("iteration %d: %v", iter, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("iteration %d: pairs %q input %q: got %q, want %q", iter, pairs, in, got, want)
		}
	}
}

func TestReplacerLarge(t *testing.T) {
	secret := "sk-ant-api03-" + strings.Repeat("Z", 90)
	var in bytes.Buffer
	for i := range 20000 {
		in.WriteString("data: {\"token\":\"abc\"}\n\n")
		if i%997 == 0 {
			in.WriteString(secret)
		}
	}
	pairs := map[string]string{secret: "sk-ant-sandpit-XXXX"}
	want := bytes.ReplaceAll(in.Bytes(), []byte(secret), []byte("sk-ant-sandpit-XXXX"))
	got, err := io.ReadAll(NewReplacer(iotest.HalfReader(bytes.NewReader(in.Bytes())), pairs))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("large stream: output differs")
	}
}

// TestReplacerNoDelay checks that text that cannot start a pattern goes out
// at once, so that server-sent events are not delayed.
func TestReplacerNoDelay(t *testing.T) {
	pr, pw := io.Pipe()
	r := NewReplacer(pr, map[string]string{"sk-ant-secret-value": "PH"})
	go func() { _, _ = pw.Write([]byte("data: hello\n\n")) }()
	buf := make([]byte, 100)
	n, err := r.Read(buf)
	if err != nil || string(buf[:n]) != "data: hello\n\n" {
		t.Fatalf("Read = %q, %v", buf[:n], err)
	}
	// A possible start of a pattern waits for more data.
	go func() { _, _ = pw.Write([]byte("x sk-ant")) }()
	n, _ = r.Read(buf)
	if string(buf[:n]) != "x " {
		t.Fatalf("Read = %q, want %q", buf[:n], "x ")
	}
	go func() { _, _ = pw.Write([]byte("-secret-value!")); _ = pw.Close() }()
	rest, err := io.ReadAll(r)
	if err != nil || string(rest) != "PH!" {
		t.Fatalf("rest = %q, %v", rest, err)
	}
}

func TestReplacerSourceError(t *testing.T) {
	boom := errors.New("boom")
	src := io.MultiReader(strings.NewReader("abc sec"), iotest.ErrReader(boom))
	r := NewReplacer(src, map[string]string{"secret": "S"})
	got, err := io.ReadAll(r)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	// The bytes that can be the start of a secret are dropped.
	if string(got) != "abc " {
		t.Fatalf("got %q", got)
	}
}

type zeroReader struct{}

func (zeroReader) Read([]byte) (int, error) { return 0, nil }

func TestReplacerNoProgress(t *testing.T) {
	_, err := io.ReadAll(NewReplacer(zeroReader{}, map[string]string{"a": "b"}))
	if !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("err = %v", err)
	}
}

func TestReplacerNoPairs(t *testing.T) {
	src := strings.NewReader("x")
	if r := NewReplacer(src, nil); r != io.Reader(src) {
		t.Fatal("NewReplacer with no pairs did not return the source")
	}
}

func FuzzReplacer(f *testing.F) {
	f.Add([]byte("hello secret world"), "secret", "S", "sec", "x", uint8(3))
	f.Add([]byte("aaaaab"), "aa", "", "aab", "Q", uint8(1))
	f.Add([]byte("abcabd"), "abd", "1", "bc", "22", uint8(2))
	f.Fuzz(func(t *testing.T, in []byte, o1, n1, o2, n2 string, chunk uint8) {
		if len(o1) > 64 || len(o2) > 64 || len(in) > 4096 {
			return
		}
		pairs := map[string]string{o1: n1, o2: n2}
		want := refReplace(in, pairs)
		sizes := []int{int(chunk%17) + 1, int(chunk%5) + 1, 0}
		got, err := readAllChecked(t, NewReplacer(&chunkReader{data: in, sizes: sizes}, pairs), int(chunk%13)+1)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("pairs %q input %q: got %q, want %q", pairs, in, got, want)
		}
	})
}

func BenchmarkReplacer(b *testing.B) {
	data := bytes.Repeat([]byte(`{"id":"msg_01","type":"message","content":[{"type":"text","text":"sure, here is some code"}]}`+"\n"), 10000)
	pairs := map[string]string{
		"sk-ant-api03-" + strings.Repeat("a", 90): "sk-ant-sandpit-1",
		"sk-proj-" + strings.Repeat("b", 100):     "sk-sandpit-2",
		"ghp_" + strings.Repeat("c", 36):          "ghp_sandpit3",
	}
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		_, _ = io.Copy(io.Discard, NewReplacer(bytes.NewReader(data), pairs))
	}
}
