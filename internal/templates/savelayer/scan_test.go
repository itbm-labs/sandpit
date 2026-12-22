package savelayer

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// naiveFind is the reference of the scanner: it checks each position of
// data for each pattern.
func naiveFind(pats []Pattern, data []byte) []string {
	var out []string
	for _, p := range pats {
		if len(p.Value) == 0 || p.Alnum < 0 || p.Alnum > MaxAlnum {
			continue
		}
		v := p.Value
		if len(v) > MaxPatternLen {
			v = v[:MaxPatternLen]
		}
		for i := 0; i+len(v) <= len(data); i++ {
			if !bytes.Equal(data[i:i+len(v)], v) {
				continue
			}
			run := 0
			for q := i + len(v); q < len(data) && run <= p.Alnum && isAlnum(data[q]); q++ {
				run++
			}
			if run == p.Alnum || p.Alnum == 0 {
				out = append(out, p.Name)
				break
			}
		}
	}
	return out
}

// streamFind scans data with a Stream, in writes of the given sizes. The
// last size repeats.
func streamFind(s *Scanner, data []byte, sizes ...int) []string {
	st := s.NewStream()
	for i := 0; len(data) > 0; i++ {
		n := sizes[min(i, len(sizes)-1)]
		n = max(1, min(n, len(data)))
		st.Write(data[:n])
		data = data[n:]
	}
	return st.Finish()
}

// generic gives the patterns of the built-in placeholder prefixes.
func generic() []Pattern {
	var out []Pattern
	for _, p := range []string{
		"sk-ant-sandpit-", "AKIASANDPIT", "sandpit-aws-", "github_pat_sandpit", "ghp_sandpit",
		"AIzaSandpit", "gsk_sandpit", "ksk_sandpit", "sk-sandpit-", "sk-or-v1-sandpit",
		"xai-sandpit", "sandpit-cs-",
	} {
		out = append(out, Pattern{Name: "placeholder " + p, Value: []byte(p), Alnum: 32})
	}
	return out
}

const alnum32 = "abcdefghijklmnopqrstuvwxyzABCDEF"

func TestScannerTable(t *testing.T) {
	secret := Pattern{Name: "secret", Value: []byte("my-very-secret-api-key-value")}
	short := Pattern{Name: "short", Value: []byte("pw123")}
	mid := Pattern{Name: "mid", Value: []byte("abcdefgh12")}
	tail := Pattern{Name: "tail16", Value: []byte(alnum32[16:])}
	pats := append([]Pattern{secret, short, mid, tail}, generic()...)
	tests := []struct {
		name string
		data string
		want []string
	}{
		{"empty", "", nil},
		{"nothing", "hello world, nothing to see here", nil},
		{"secret", "x=my-very-secret-api-key-value\n", []string{"secret"}},
		{"secret prefix only", "my-very-secret-api-key-valu", nil},
		{"short", "password=pw123", []string{"short"}},
		{"mid", "zzabcdefgh12zz", []string{"mid"}},
		{"placeholder", "KEY=sk-ant-sandpit-" + alnum32 + "\n", []string{"tail16", "placeholder sk-ant-sandpit-"}},
		{"placeholder at the end", "sk-ant-sandpit-" + alnum32, []string{"tail16", "placeholder sk-ant-sandpit-"}},
		{"placeholder too short", "sk-ant-sandpit-" + alnum32[:31] + "!", nil},
		{"placeholder too long", "sk-ant-sandpit-" + alnum32 + "G", []string{"tail16"}},
		{"placeholder after alnum", "xsk-sandpit-" + strings.Repeat("Z", 32) + "\"", []string{"placeholder sk-sandpit-"}},
		{"two prefixes", "AKIASANDPITAKIASANDPIT" + strings.Repeat("9", 21) + " ", []string{"placeholder AKIASANDPIT"}},
		{"custom", "sandpit-cs-" + strings.Repeat("q", 32), []string{"placeholder sandpit-cs-"}},
		{"all", "pw123 my-very-secret-api-key-value abcdefgh12", []string{"secret", "short", "mid"}},
	}
	s := NewScanner(pats)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := s.Find([]byte(tc.data)); !slices.Equal(got, tc.want) {
				t.Errorf("Find = %q, want %q", got, tc.want)
			}
			if got := naiveFind(pats, []byte(tc.data)); !slices.Equal(got, tc.want) {
				t.Errorf("naiveFind = %q, want %q (the test is wrong)", got, tc.want)
			}
			for _, n := range []int{1, 2, 3, 7, 16} {
				if got := streamFind(s, []byte(tc.data), n); !slices.Equal(got, tc.want) {
					t.Errorf("stream of %d-byte writes = %q, want %q", n, got, tc.want)
				}
			}
		})
	}
}

// TestScannerAnchors checks patterns of each length at each alignment.
func TestScannerAnchors(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for n := 1; n <= 40; n++ {
		v := make([]byte, n)
		for i := range v {
			v[i] = byte('a' + rng.IntN(26))
		}
		s := NewScanner([]Pattern{{Name: "p", Value: v}})
		for off := 0; off < 20; off++ {
			data := append(bytes.Repeat([]byte{'.'}, off), v...)
			data = append(data, "...."...)
			if got := s.Find(data); !slices.Equal(got, []string{"p"}) {
				t.Fatalf("length %d at offset %d: Find = %q", n, off, got)
			}
			if got := s.Find(data[:len(data)-5]); got != nil {
				t.Fatalf("length %d at offset %d, cut: Find = %q", n, off, got)
			}
		}
	}
}

// TestScannerTails checks matches that span the writes of a stream and the
// internal buffer of a Stream.
func TestScannerTails(t *testing.T) {
	long := Pattern{Name: "long", Value: bytes.Repeat([]byte("0123456789abcdef"), 300)}
	pats := append([]Pattern{
		{Name: "secret", Value: []byte("this-is-the-secret-value")},
		{Name: "eight", Value: []byte("8bytes!!")},
		{Name: "tiny", Value: []byte("q#z")},
		long,
	}, generic()...)
	s := NewScanner(pats)
	rng := rand.New(rand.NewPCG(3, 4))
	plants := [][]byte{
		[]byte("this-is-the-secret-value"),
		[]byte("8bytes!!"),
		[]byte("q#z"),
		long.Value,
		[]byte("sk-ant-sandpit-" + alnum32 + ";"),
		[]byte("ghp_sandpit" + alnum32),
		[]byte("ghp_sandpit" + alnum32 + "x"), // 33 characters: no match
	}
	for iter := range 100 {
		data := make([]byte, 64<<10+rng.IntN(100<<10))
		for i := range data {
			data[i] = byte(' ' + rng.IntN(95))
		}
		for range 1 + rng.IntN(3) {
			p := plants[rng.IntN(len(plants))]
			// Put matches near the edges of the internal buffer.
			at := rng.IntN(len(data) - len(p) + 1)
			if rng.IntN(2) == 0 {
				edge := streamChunk + s.span - 1
				at = max(0, min(len(data)-len(p), edge-rng.IntN(len(p)+2)))
			}
			copy(data[at:], p)
		}
		want := naiveFind(pats, data)
		sizes := []int{1 + rng.IntN(100000)}
		if iter%3 == 0 {
			sizes = []int{1 + rng.IntN(7), 1 + rng.IntN(5000)}
		}
		if got := streamFind(s, data, sizes...); !slices.Equal(got, want) {
			t.Fatalf("iteration %d (writes %v): stream = %q, want %q", iter, sizes, got, want)
		}
		if got := s.Find(data); !slices.Equal(got, want) {
			t.Fatalf("iteration %d: Find = %q, want %q", iter, got, want)
		}
	}
}

// TestScannerPrefixes checks values that are cut, and parts of values.
func TestScannerPrefixes(t *testing.T) {
	big := bytes.Repeat([]byte("abcdefghijklmnopqrstuvwxyz012345"), 200) // 6400 bytes
	s := NewScanner([]Pattern{{Name: "big", Value: big}, {Name: "key", Value: []byte("0123456789ABCDEFGHIJ")}})
	if got := s.Find(big[:MaxPatternLen]); !slices.Equal(got, []string{"big"}) {
		t.Errorf("the first MaxPatternLen bytes: Find = %q", got)
	}
	if got := s.Find(big[:MaxPatternLen-1]); got != nil {
		t.Errorf("one byte less: Find = %q", got)
	}
	if got := s.Find(big[1 : MaxPatternLen+1]); got != nil {
		t.Errorf("a shifted part: Find = %q", got)
	}
	// Only the whole value counts, not its last characters.
	if got := s.Find([]byte("xx" + "ABCDEFGHIJ")); got != nil {
		t.Errorf("last characters: Find = %q", got)
	}
	// The scanner keeps its own copy of the values.
	v := []byte("mutable-secret-value")
	s = NewScanner([]Pattern{{Name: "m", Value: v}})
	copy(v, "XXXXXXX")
	if got := s.Find([]byte("mutable-secret-value")); !slices.Equal(got, []string{"m"}) {
		t.Errorf("after a change of the caller's slice: Find = %q", got)
	}
}

func TestScannerIgnores(t *testing.T) {
	s := NewScanner([]Pattern{
		{Name: "empty"},
		{Name: "negative", Value: []byte("abc"), Alnum: -1},
		{Name: "too many", Value: []byte("abc"), Alnum: MaxAlnum + 1},
		{Name: "ok", Value: []byte("abc"), Alnum: MaxAlnum},
	})
	if s.Len() != 1 {
		t.Errorf("Len = %d, want 1", s.Len())
	}
	if got := s.Find([]byte("abc" + strings.Repeat("x", MaxAlnum))); !slices.Equal(got, []string{"ok"}) {
		t.Errorf("Find = %q", got)
	}
	if got := NewScanner(nil).Find([]byte("anything")); got != nil {
		t.Errorf("empty scanner: Find = %q", got)
	}
	// Two patterns with one value both report.
	s = NewScanner([]Pattern{{Name: "a", Value: []byte("same-value-here")}, {Name: "b", Value: []byte("same-value-here")}})
	if got := s.Find([]byte("--same-value-here--")); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("same value: Find = %q", got)
	}
}

func TestStreamReset(t *testing.T) {
	s := NewScanner([]Pattern{{Name: "p", Value: []byte("needle-in-a-haystack")}})
	st := s.NewStream()
	st.Write([]byte("xx needle-in-"))
	st.Reset()
	st.Write([]byte("a-haystack"))
	if got := st.Finish(); got != nil {
		t.Errorf("after Reset: Finish = %q", got)
	}
	st.Reset()
	st.Write([]byte("needle-in-a-haystack"))
	if got := st.Finish(); !slices.Equal(got, []string{"p"}) {
		t.Errorf("Finish = %q", got)
	}
	if !st.Any() {
		t.Error("Any = false after a match")
	}
}

// benchPatterns are the patterns of a usual template save: the
// placeholders of a sandbox and their last 16 characters, bound secret
// values, the generic placeholder patterns and OAuth placeholders.
func benchPatterns(rng *rand.Rand) []Pattern {
	word := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = alnum32[rng.IntN(len(alnum32))]
		}
		return b
	}
	var pats []Pattern
	for i, prefix := range []string{"sk-ant-sandpit-", "ghp_sandpit", "sk-sandpit-", "AKIASANDPIT", "sandpit-aws-", "sandpit-cs-"} {
		ph := append([]byte(prefix), word(32)...)
		pats = append(pats,
			Pattern{Name: fmt.Sprintf("placeholder %d", i), Value: ph},
			Pattern{Name: fmt.Sprintf("placeholder end %d", i), Value: ph[len(ph)-16:]})
	}
	for i, n := range []int{8, 20, 40, 51, 108} {
		pats = append(pats, Pattern{Name: fmt.Sprintf("secret %d", i), Value: word(n)})
	}
	pats = append(pats, generic()...)
	for i := range 8 {
		pats = append(pats, Pattern{Name: fmt.Sprintf("oauth %d", i), Value: append([]byte("sandpit-oauth-"), word(48)...)})
	}
	return pats
}

// benchData is text and binary data, with parts of the prefixes, so that
// the filter has false hits.
func benchData(rng *rand.Rand, n int) []byte {
	words := []string{"the", "sandbox", "sand", "pit", "sk-", "key", "func", "return", "ghp_", "AKIA",
		"import", "package", "{", "}", "\n", "  ", "sandpit", "token", "=", "\"", "0x1f", "error"}
	var b bytes.Buffer
	for b.Len() < n {
		if rng.IntN(8) == 0 {
			for range 512 {
				b.WriteByte(byte(rng.Uint32()))
			}
			continue
		}
		b.WriteString(words[rng.IntN(len(words))])
		b.WriteByte(' ')
	}
	return b.Bytes()[:n]
}

// BenchmarkScanner measures a Stream on 64 MiB of data in 64 KiB writes,
// as Filter writes the content of a file. The target is 500 MB/s or more.
func BenchmarkScanner(b *testing.B) {
	rng := rand.New(rand.NewPCG(5, 6))
	pats := benchPatterns(rng)
	data := benchData(rng, 64<<20)
	s := NewScanner(pats)
	st := s.NewStream()
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		st.Reset()
		for i := 0; i < len(data); i += copyBuf {
			st.Write(data[i:min(i+copyBuf, len(data))])
		}
		if got := st.Finish(); got != nil {
			b.Fatalf("found %q in the benchmark data", got)
		}
	}
}
