//go:build linux

package agent

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"slices"
	"unicode/utf8"

	"golang.org/x/crypto/cryptobyte"
	"golang.org/x/crypto/cryptobyte/asn1"
)

// ASN.1 string types that crypto/cryptobyte/asn1 does not name.
const (
	asn1VisibleString   = asn1.Tag(26)
	asn1UniversalString = asn1.Tag(28)
	asn1BMPString       = asn1.Tag(30)
)

var errSubjectName = errors.New("the subject of the certificate is not valid")

// subjectHash returns the hash that OpenSSL gives to the subject name of a
// certificate ("openssl x509 -subject_hash"). OpenSSL finds a CA in a
// folder of certificates (CApath, for example /etc/ssl/certs) by a file
// with the name "<hash>.0". rawSubject is the DER name of the certificate
// (x509.Certificate.RawSubject).
//
// The hash is the first 4 bytes of the SHA-1 sum of the canonical name,
// as a little-endian number. SHA-1 only makes a file name here.
func subjectHash(rawSubject []byte) (uint32, error) {
	canon, err := canonicalName(rawSubject)
	if err != nil {
		return 0, err
	}
	sum := sha1.Sum(canon)
	return binary.LittleEndian.Uint32(sum[:4]), nil
}

// canonicalName returns the canonical form of a DER name, as
// x509_name_canon of OpenSSL makes it: the RDN sets with no outer
// sequence. In each set, a text value is a UTF8String with canonicalText,
// and the values have the order of DER.
func canonicalName(rawSubject []byte) ([]byte, error) {
	in := cryptobyte.String(rawSubject)
	var name cryptobyte.String
	if !in.ReadASN1(&name, asn1.SEQUENCE) || !in.Empty() {
		return nil, errSubjectName
	}
	var out cryptobyte.Builder
	for !name.Empty() {
		var set cryptobyte.String
		if !name.ReadASN1(&set, asn1.SET) || set.Empty() {
			return nil, errSubjectName
		}
		var items [][]byte
		for !set.Empty() {
			item, err := canonicalAttribute(&set)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		slices.SortFunc(items, bytes.Compare)
		out.AddASN1(asn1.SET, func(b *cryptobyte.Builder) {
			for _, it := range items {
				b.AddBytes(it)
			}
		})
	}
	return out.Bytes()
}

// canonicalAttribute reads one attribute (an object identifier and a
// value) of an RDN set, and returns its canonical DER form.
func canonicalAttribute(set *cryptobyte.String) ([]byte, error) {
	var attr, oid, value, raw cryptobyte.String
	var tag asn1.Tag
	if !set.ReadASN1(&attr, asn1.SEQUENCE) || !attr.ReadASN1Element(&oid, asn1.OBJECT_IDENTIFIER) ||
		!attr.ReadAnyASN1Element(&raw, &tag) || !attr.Empty() {
		return nil, errSubjectName
	}
	elem := raw
	if !elem.ReadAnyASN1(&value, &tag) {
		return nil, errSubjectName
	}
	text, isText, err := nameText(tag, value)
	if err != nil {
		return nil, err
	}
	var b cryptobyte.Builder
	b.AddASN1(asn1.SEQUENCE, func(b *cryptobyte.Builder) {
		b.AddBytes(oid)
		if !isText {
			b.AddBytes(raw)
			return
		}
		b.AddASN1(asn1.UTF8String, func(b *cryptobyte.Builder) { b.AddBytes(canonicalText(text)) })
	})
	return b.Bytes()
}

// nameText returns the value of a string type as UTF-8. isText is false
// for a type that OpenSSL keeps as it is, for example a NumericString.
func nameText(tag asn1.Tag, value []byte) (text []byte, isText bool, err error) {
	switch tag {
	case asn1.UTF8String:
		if !utf8.Valid(value) {
			return nil, false, errSubjectName
		}
		return value, true, nil
	case asn1.PrintableString, asn1.T61String, asn1.IA5String, asn1VisibleString:
		// OpenSSL reads each byte as one Latin-1 character.
		for _, c := range value {
			text = utf8.AppendRune(text, rune(c))
		}
		return text, true, nil
	case asn1BMPString, asn1UniversalString:
		size := 2
		if tag == asn1UniversalString {
			size = 4
		}
		if len(value)%size != 0 {
			return nil, false, errSubjectName
		}
		for ; len(value) > 0; value = value[size:] {
			var r uint32
			for _, c := range value[:size] {
				r = r<<8 | uint32(c)
			}
			if r > utf8.MaxRune || !utf8.ValidRune(rune(r)) {
				return nil, false, errSubjectName
			}
			text = utf8.AppendRune(text, rune(r))
		}
		return text, true, nil
	}
	return nil, false, nil
}

// canonicalText removes the white space at the ends of s, makes one space
// of each other run of white space, and changes the ASCII letters to lower
// case.
func canonicalText(s []byte) []byte {
	out := make([]byte, 0, len(s))
	for _, f := range bytes.FieldsFunc(s, func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' }) {
		if len(out) > 0 {
			out = append(out, ' ')
		}
		for _, c := range f {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			out = append(out, c)
		}
	}
	return out
}
