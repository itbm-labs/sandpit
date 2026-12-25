package review

import (
	"compress/zlib"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
)

// This file has the two Git formats that a patch needs for a file: the ID
// of a blob, and the "GIT binary patch" part with the content of a binary
// file. The formats are those of gitformat-pack(5) and of binary-patch in
// the source of Git.

const (
	// gitLineBytes is the number of bytes in a full line of a binary
	// patch.
	gitLineBytes = 52
	// gitAlphabet is the base85 alphabet of Git. It is not the alphabet of
	// encoding/ascii85.
	gitAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz!#$%&()*+-;<=>?@^_`{|}~"
)

// blobID gives the full object ID of a Git blob with the content data.
// Most repositories use SHA-1. The ID names the content, and nothing in
// Sandpit trusts it: the apply uses SHA-256 (Digest).
func blobID(data []byte, sha256Repo bool) string {
	var h hash.Hash
	if sha256Repo {
		h = sha256.New()
	} else {
		h = sha1.New()
	}
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// zeroID is the object ID for a side that does not exist.
func zeroID(sha256Repo bool) string {
	n := sha1.Size
	if sha256Repo {
		n = sha256.Size
	}
	return hex.EncodeToString(make([]byte, n))
}

// binaryPatchSize gives the largest size of the binary patch between two
// contents with old and new bytes. Compressed data that does not get
// smaller has 5 more bytes for each block of 64 KiB, and the header and
// the end of a zlib stream.
func binaryPatchSize(old, new int64) int64 {
	size := int64(len("GIT binary patch\n"))
	for _, n := range []int64{old, new} {
		z := n + 5*(n/65535+2) + 16
		// Each line has a length byte, 65 characters and a newline.
		size += int64(len("literal 18446744073709551615\n\n")) + (z/gitLineBytes+1)*67
	}
	return size
}

// writeBinaryPatch writes the "GIT binary patch" part of a file to w: the
// new content, and then the old content, so that "git apply -R" works. It
// writes the full contents, and no deltas.
func writeBinaryPatch(w io.Writer, old, new []byte) error {
	if _, err := io.WriteString(w, "GIT binary patch\n"); err != nil {
		return err
	}
	for _, data := range [][]byte{new, old} {
		if err := writeLiteral(w, data); err != nil {
			return err
		}
	}
	return nil
}

// writeLiteral writes one content of a binary patch.
func writeLiteral(w io.Writer, data []byte) error {
	if _, err := fmt.Fprintf(w, "literal %d\n", len(data)); err != nil {
		return err
	}
	lw := &gitLineWriter{w: w}
	zw := zlib.NewWriter(lw)
	if _, err := zw.Write(data); err != nil {
		return err
	}
	if err := errors.Join(zw.Close(), lw.flush()); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}

// gitLineWriter writes bytes as the lines of a binary patch: a character
// for the number of bytes (A to Z for 1 to 26, a to z for 27 to 52), then
// the bytes in base85, with zero bytes up to a multiple of 4.
type gitLineWriter struct {
	w   io.Writer
	buf []byte
	out []byte
}

func (l *gitLineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		k := min(gitLineBytes-len(l.buf), len(p))
		l.buf = append(l.buf, p[:k]...)
		p = p[k:]
		if len(l.buf) == gitLineBytes {
			if err := l.flush(); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

// flush writes the bytes in buf as a line.
func (l *gitLineWriter) flush() error {
	n := len(l.buf)
	if n == 0 {
		return nil
	}
	c := byte('A' + n - 1)
	if n > 26 {
		c = byte('a' + n - 27)
	}
	l.out = append(l.out[:0], c)
	for i := 0; i < n; i += 4 {
		var v uint32
		for j := range 4 {
			v <<= 8
			if i+j < n {
				v |= uint32(l.buf[i+j])
			}
		}
		var g [5]byte
		for j := 4; j >= 0; j-- {
			g[j] = gitAlphabet[v%85]
			v /= 85
		}
		l.out = append(l.out, g[:]...)
	}
	l.out = append(l.out, '\n')
	l.buf = l.buf[:0]
	_, err := l.w.Write(l.out)
	return err
}
