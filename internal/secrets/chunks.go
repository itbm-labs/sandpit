package secrets

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Keychain value chunks.
//
// The OS keychains limit the size of one item. Credential Manager on
// Windows takes at most 2560 bytes. go-keyring on macOS refuses a security
// command over 4096 bytes, and the command holds the value in base64. A
// secret value can be MaxValueSize (64 KiB). So the keychain backend splits
// a large value into parts:
//
//   - The encoded value (encodeKeychainValue) of at most chunkSize bytes
//     goes in the main item "<scope>/<name>", as before.
//   - A longer encoded value goes in part items "<scope>/<name>#<gen>.<i>",
//     with i from 0 to n-1. Each part holds at most chunkSize bytes.
//   - The main item then holds the header
//     "sandpit-chunks:1:<gen>:<n>:<sha256>". The hash is the SHA-256 of the
//     encoded value, in lower-case hex.
//
// gen is the generation of the parts. Each chunked write uses the next
// generation, so the new parts never replace the parts that the current
// header names. A chunked write after a single value starts again at
// generation 1. A write puts the parts first, then the header, then
// deletes the old parts. The header is the commit point: if the write
// stops before the header, a read still gets the old value. The parts of
// a write that stopped stay until the next write or delete of the same
// secret removes them.
//
// A read checks the hash of the joined parts. A main item with no header
// prefix is a single item, so the items of older versions still read.
// Names of secrets cannot contain "#", so a part item never has the name
// of a secret.

const (
	// chunkPrefix starts the header in the main item.
	chunkPrefix = "sandpit-chunks:"
	// chunkVersion is the version of the chunk format.
	chunkVersion = 1
	// chunkSize is the largest part, in bytes of the encoded value. An
	// encoded value of at most chunkSize bytes is a single item.
	chunkSize = 1800
	// maxEncodedLen is the longest encoded value: the base64 form of a
	// binary value of MaxValueSize bytes.
	maxEncodedLen = len(b64Prefix) + (MaxValueSize+2)/3*4
	// maxChunks is the largest number of parts. A part never splits a
	// UTF-8 character, so a part of text can be up to utf8.UTFMax-1
	// bytes shorter than chunkSize.
	maxChunks = (maxEncodedLen + chunkSize - utf8.UTFMax) / (chunkSize - utf8.UTFMax + 1)
	// maxHeaderLen is the longest header: the prefix, the version, a
	// 20-digit generation, a 2-digit count, the hash and 3 colons.
	maxHeaderLen = len(chunkPrefix) + 1 + 20 + 2 + sha256.Size*2 + 3
)

// Errors of the chunk codec. They never contain a value or a hash.
var (
	errChunkHeader = errors.New("the keychain item has a bad chunk header")
	// errChunkDamaged is returned when a part is missing or has the wrong
	// size, or when the hash of the parts is wrong. A write that runs at
	// the same time as the read can cause it.
	errChunkDamaged = errors.New("the parts of the keychain item are missing or damaged")
)

// chunkHeader is the parsed header of a chunked value.
type chunkHeader struct {
	gen uint64
	n   int
	sum [sha256.Size]byte
}

// String returns the header in its one canonical form.
func (h chunkHeader) String() string {
	var b strings.Builder
	b.Grow(maxHeaderLen)
	b.WriteString(chunkPrefix)
	b.WriteString(strconv.Itoa(chunkVersion))
	b.WriteByte(':')
	b.WriteString(strconv.FormatUint(h.gen, 10))
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(h.n))
	b.WriteByte(':')
	b.WriteString(hex.EncodeToString(h.sum[:]))
	return b.String()
}

// isChunkHeader tells if a main item holds a chunk header (maybe a bad
// one) and not a single value.
func isChunkHeader(s string) bool { return strings.HasPrefix(s, chunkPrefix) }

// parseChunkHeader parses a header. It accepts only the canonical form that
// String writes: no leading zeros, no signs, no spaces, a generation of at
// least 1, 1 to maxChunks parts and a lower-case hash.
func parseChunkHeader(s string) (chunkHeader, error) {
	var h chunkHeader
	if len(s) > maxHeaderLen {
		return h, errChunkHeader
	}
	rest, ok := strings.CutPrefix(s, chunkPrefix)
	if !ok {
		return h, errChunkHeader
	}
	fields := strings.Split(rest, ":")
	if len(fields) != 4 || fields[0] != strconv.Itoa(chunkVersion) {
		return h, errChunkHeader
	}
	gen, ok := parseDecimal(fields[1], math.MaxUint64)
	if !ok || gen == 0 {
		return h, errChunkHeader
	}
	n, ok := parseDecimal(fields[2], uint64(maxChunks))
	if !ok || n == 0 {
		return h, errChunkHeader
	}
	if len(fields[3]) != sha256.Size*2 || strings.ToLower(fields[3]) != fields[3] {
		return h, errChunkHeader
	}
	if _, err := hex.Decode(h.sum[:], []byte(fields[3])); err != nil {
		return h, errChunkHeader
	}
	h.gen, h.n = gen, int(n)
	return h, nil
}

// parseDecimal parses a decimal number of at most limit. It refuses an
// empty text, leading zeros and any character that is not a digit.
func parseDecimal(s string, limit uint64) (uint64, bool) {
	if s == "" || len(s) > 20 || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil || v > limit {
		return 0, false
	}
	return v, true
}

// splitChunks cuts an encoded value into parts of at most chunkSize bytes.
// A cut never splits a UTF-8 character, so each part of a text value is
// valid text: the keychains store text. The encoded value is valid UTF-8
// or base64, so a cut moves back at most utf8.UTFMax-1 bytes.
func splitChunks(enc string) []string {
	parts := make([]string, 0, len(enc)/chunkSize+1)
	for len(enc) > chunkSize {
		cut := chunkSize
		for back := 0; back < utf8.UTFMax-1 && !utf8.RuneStart(enc[cut]); back++ {
			cut--
		}
		if !utf8.RuneStart(enc[cut]) {
			// Not valid UTF-8 here. Cut at the limit.
			cut = chunkSize
		}
		parts = append(parts, enc[:cut])
		enc = enc[cut:]
	}
	if enc != "" {
		parts = append(parts, enc)
	}
	return parts
}

// newChunkHeader returns the header for the parts of enc in generation
// gen.
func newChunkHeader(enc string, gen uint64, n int) chunkHeader {
	return chunkHeader{gen: gen, n: n, sum: sha256.Sum256([]byte(enc))}
}

// joinChunks joins the parts that a header names and checks them. It
// returns errChunkDamaged when the count, a size, the total size or the
// hash is wrong.
func joinChunks(h chunkHeader, parts []string) (string, error) {
	if len(parts) != h.n {
		return "", errChunkDamaged
	}
	total := 0
	for _, p := range parts {
		if p == "" || len(p) > chunkSize {
			return "", errChunkDamaged
		}
		total += len(p)
	}
	if total > maxEncodedLen {
		return "", errChunkDamaged
	}
	var b strings.Builder
	b.Grow(total)
	for _, p := range parts {
		b.WriteString(p)
	}
	enc := b.String()
	if sha256.Sum256([]byte(enc)) != h.sum {
		return "", errChunkDamaged
	}
	return enc, nil
}

// partUser returns the keychain user of part i of generation gen.
func partUser(k key, gen uint64, i int) string {
	return k.String() + "#" + strconv.FormatUint(gen, 10) + "." + strconv.Itoa(i)
}

// nextGen returns the generation after gen. It starts again at 1 after the
// largest value.
func nextGen(gen uint64) uint64 {
	if gen == math.MaxUint64 {
		return 1
	}
	return gen + 1
}

// prevGen returns the generation before gen. It is the inverse of nextGen.
func prevGen(gen uint64) uint64 {
	if gen <= 1 {
		return math.MaxUint64
	}
	return gen - 1
}
