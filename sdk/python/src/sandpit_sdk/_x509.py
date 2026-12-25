"""Read the few fields of an X.509 certificate that the SDK checks.

The ssl module of Python cannot read a certificate from memory. This
module reads the DER form: the end of the validity (notAfter) and the URI
names of the subject alternative names. It reads only these fields, and it
refuses data that is not valid DER for them. The ssl module checks the
signatures and the chain.
"""

from __future__ import annotations

import base64
import binascii
import datetime
import re
from dataclasses import dataclass

__all__ = ["CertificateError", "CertificateInfo", "parse_certificate", "pem_blocks"]

# The OID 2.5.29.17 (subjectAltName), in DER.
_SAN_OID = bytes([0x55, 0x1D, 0x11])

# The largest certificate that the SDK reads, in bytes.
_MAX_DER = 64 * 1024

_PEM_RE_CACHE: dict[str, re.Pattern[str]] = {}


class CertificateError(ValueError):
    """The data is not a valid certificate."""


@dataclass(frozen=True)
class CertificateInfo:
    """The fields of a certificate that the SDK checks."""

    not_after: datetime.datetime
    """The end of the validity, in UTC."""
    uris: tuple[str, ...]
    """The URI names of the subject alternative names, with the scheme in lower case."""


def pem_blocks(text: str, label: str) -> list[bytes]:
    """Return the DER bytes of the PEM blocks of the type label in text.

    A block whose base64 text is not valid is left out.
    """
    pattern = _PEM_RE_CACHE.get(label)
    if pattern is None:
        pattern = re.compile(f"-----BEGIN {re.escape(label)}-----(.*?)-----END {re.escape(label)}-----", re.DOTALL)
        _PEM_RE_CACHE[label] = pattern
    out: list[bytes] = []
    for m in pattern.finditer(text):
        body = "".join(line for line in m.group(1).splitlines() if ":" not in line)
        try:
            out.append(base64.b64decode("".join(body.split()), validate=True))
        except (binascii.Error, ValueError):
            continue
    return out


def _tlv(data: bytes, pos: int, end: int) -> tuple[int, int, int]:
    # Read one DER element at pos. Return the tag, and the start and the
    # end of the content.
    if pos + 2 > end:
        raise CertificateError("short element")
    tag = data[pos]
    if tag & 0x1F == 0x1F:
        raise CertificateError("long tag")
    length = data[pos + 1]
    pos += 2
    if length & 0x80:
        n = length & 0x7F
        if n == 0 or n > 3 or pos + n > end:
            raise CertificateError("bad length")
        length = int.from_bytes(data[pos : pos + n], "big")
        pos += n
    if pos + length > end:
        raise CertificateError("bad length")
    return tag, pos, pos + length


def _expect(data: bytes, pos: int, end: int, tag: int) -> tuple[int, int]:
    t, start, stop = _tlv(data, pos, end)
    if t != tag:
        raise CertificateError("unexpected element")
    return start, stop


def _parse_time(tag: int, raw: bytes) -> datetime.datetime:
    try:
        text = raw.decode("ascii")
    except UnicodeDecodeError:
        raise CertificateError("bad time") from None
    if tag == 0x17 and re.fullmatch(r"[0-9]{12}Z", text):
        year = int(text[0:2])
        year += 2000 if year < 50 else 1900
        rest = text[2:]
    elif tag == 0x18 and re.fullmatch(r"[0-9]{14}Z", text):
        year = int(text[0:4])
        rest = text[4:]
    else:
        raise CertificateError("bad time")
    try:
        return datetime.datetime(
            year,
            int(rest[0:2]),
            int(rest[2:4]),
            int(rest[4:6]),
            int(rest[6:8]),
            int(rest[8:10]),
            tzinfo=datetime.UTC,
        )
    except ValueError:
        raise CertificateError("bad time") from None


def _uris(data: bytes, start: int, end: int) -> list[str]:
    # Read the URI names of the extension value of subjectAltName.
    s, e = _expect(data, start, end, 0x30)
    if e != end:
        raise CertificateError("bad subjectAltName")
    out: list[str] = []
    pos = s
    while pos < e:
        tag, cs, ce = _tlv(data, pos, e)
        pos = ce
        if tag != 0x86:
            continue
        try:
            uri = data[cs:ce].decode("ascii")
        except UnicodeDecodeError:
            raise CertificateError("bad URI name") from None
        colon = uri.find(":")
        # As in Go's url.URL.String, the scheme is in lower case.
        out.append(uri[:colon].lower() + uri[colon:] if colon > 0 else uri)
    return out


def parse_certificate(der: bytes) -> CertificateInfo:
    """Read the end of the validity and the URI names of a DER certificate."""
    if len(der) > _MAX_DER:
        raise CertificateError("the certificate is too large")
    n = len(der)
    cs, ce = _expect(der, 0, n, 0x30)
    if ce != n:
        raise CertificateError("data after the certificate")
    ts, te = _expect(der, cs, ce, 0x30)
    pos = ts
    tag, _, end = _tlv(der, pos, te)
    if tag == 0xA0:
        pos = end
        tag, _, end = _tlv(der, pos, te)
    if tag != 0x02:
        raise CertificateError("no serial number")
    pos = end
    # signature, issuer
    for _ in range(2):
        _, pos = _expect(der, pos, te, 0x30)
    vs, ve = _expect(der, pos, te, 0x30)
    pos = ve
    t1, _, e1 = _tlv(der, vs, ve)
    if t1 not in (0x17, 0x18):
        raise CertificateError("bad validity")
    t2, s2, e2 = _tlv(der, e1, ve)
    if e2 != ve:
        raise CertificateError("bad validity")
    not_after = _parse_time(t2, der[s2:e2])
    # subject, subjectPublicKeyInfo
    for _ in range(2):
        _, pos = _expect(der, pos, te, 0x30)
    uris: list[str] = []
    while pos < te:
        tag, s, e = _tlv(der, pos, te)
        pos = e
        if tag != 0xA3:
            continue
        xs, xe = _expect(der, s, e, 0x30)
        xpos = xs
        while xpos < xe:
            es, ee = _expect(der, xpos, xe, 0x30)
            xpos = ee
            os_, oe = _expect(der, es, ee, 0x06)
            oid = der[os_:oe]
            vpos = oe
            vt, vs_, ve_ = _tlv(der, vpos, ee)
            if vt == 0x01:
                vt, vs_, ve_ = _tlv(der, ve_, ee)
            if vt != 0x04:
                raise CertificateError("bad extension")
            if oid == _SAN_OID:
                uris.extend(_uris(der, vs_, ve_))
    return CertificateInfo(not_after=not_after, uris=tuple(uris))
