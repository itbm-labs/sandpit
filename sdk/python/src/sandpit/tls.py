"""Read and check the client bundle of a tcp:// host, and make the TLS settings.

The format of a bundle is sandpit-tls-client/1. The rules are the rules of
the Go SDK (pkg/client/transport_tls.go). A connection to a tcp:// host
always uses TLS 1.3, sends a client certificate and checks the server
certificate.
"""

from __future__ import annotations

import contextlib
import datetime
import json
import os
import shutil
import ssl
import stat
import sys
import tempfile
from collections.abc import Iterator, Sequence
from dataclasses import dataclass, field
from typing import Any, NoReturn

from ._x509 import CertificateError, parse_certificate, pem_blocks
from .errors import HostError, TLSBundleError
from .host import parse_tcp_host
from .text import clean_text, go_quote

__all__ = [
    "MAX_TLS_BUNDLE_SIZE",
    "MAX_TOKEN_LENGTH",
    "TLS_BUNDLE_FORMAT",
    "TLSBundle",
    "TLSOptions",
    "check_token",
    "parse_tls_bundle",
    "read_tls_bundle",
    "ssl_context",
]

TLS_BUNDLE_FORMAT = "sandpit-tls-client/1"
"""The format of a client bundle that this SDK reads."""

MAX_TLS_BUNDLE_SIZE = 64 * 1024
"""The largest client bundle file that the SDK reads, in bytes."""

MAX_TOKEN_LENGTH = 512
"""The longest API token, in bytes."""

# The start of the URI name of a client certificate that is for one token:
# sandpit:token:<token ID>.
_TOKEN_URI_PREFIX = "sandpit:token:"


@dataclass(frozen=True)
class TLSOptions:
    """The TLS settings of a connection to a tcp:// host.

    All values are PEM text. The connection always uses TLS 1.3 and checks
    the server certificate. The text form of the settings never has the
    private key.
    """

    cert: str = field(repr=False)
    """The client certificate, with its chain."""
    key: str = field(repr=False)
    """The private key of the client certificate."""
    ca: str | Sequence[str] | None = field(default=None, repr=False)
    """The CA certificates of the server certificate. With no value, the
    connection uses the CA certificates of the system."""
    servername: str | None = None
    """The name in the server certificate. The default is the host name of the tcp:// host."""


@dataclass(frozen=True)
class TLSBundle:
    """A client bundle that parse_tls_bundle or read_tls_bundle checked.

    The text form of the bundle never has the private key or the token.
    """

    host: str
    """The tcp:// host of the daemon, for example "tcp://server:7443"."""
    token: str = field(repr=False)
    """The API token of the bundle."""
    token_id: str
    """The ID of the token."""
    ca_pem: str = field(repr=False)
    """The CA certificate of the server certificate."""
    cert_pem: str = field(repr=False)
    """The client certificate."""
    key_pem: str = field(repr=False)
    """The private key of the client certificate."""
    not_after: datetime.datetime
    """The end of the validity of the client certificate, in UTC."""
    raw: dict[str, Any] = field(repr=False, compare=False)
    """The JSON object of the bundle."""

    def tls_options(self) -> TLSOptions:
        """Return the TLS settings of the bundle."""
        return TLSOptions(cert=self.cert_pem, key=self.key_pem, ca=self.ca_pem)


def check_token(token: str) -> None:
    """Check the value of an API token.

    A token has at most 512 bytes, and only visible ASCII characters. The
    message of the error never has the value.
    """
    if len(token.encode("utf-8", "surrogatepass")) > MAX_TOKEN_LENGTH:
        raise ValueError("the API token is too long")
    for ch in token:
        c = ord(ch)
        if c <= 0x20 or c >= 0x7F:
            raise ValueError(
                "the API token has a character that is not allowed: "
                "a token has only visible ASCII characters, with no space or line break"
            )


def _str(v: Any) -> str:
    return v if isinstance(v, str) else ""


def parse_tls_bundle(data: str | bytes) -> TLSBundle:
    """Read a client bundle from its JSON text, and check it.

    It checks the format, the tcp:// host, the token, the CA certificate,
    the client certificate and its key, and the token ID in the
    certificate. It does not check the expiry: read_tls_bundle does.
    """
    raw_bytes = data.encode("utf-8", "surrogatepass") if isinstance(data, str) else bytes(data)
    if len(raw_bytes) > MAX_TLS_BUNDLE_SIZE:
        raise TLSBundleError(f"the bundle is larger than {MAX_TLS_BUNDLE_SIZE} bytes")
    try:
        o = json.loads(raw_bytes)
    except (ValueError, RecursionError):
        raise TLSBundleError("the bundle is not a valid JSON object") from None
    if not isinstance(o, dict):
        raise TLSBundleError("the bundle is not a valid JSON object")
    fmt = _str(o.get("format"))
    if fmt != TLS_BUNDLE_FORMAT:
        raise TLSBundleError(
            f"the bundle has the format {go_quote(clean_text(fmt, 64))}; this client reads {TLS_BUNDLE_FORMAT}"
        )
    host = _str(o.get("host"))
    try:
        if not host.startswith("tcp://"):
            raise HostError("not tcp")
        parse_tcp_host(host)
    except HostError:
        raise TLSBundleError("the host of the bundle is not a valid tcp://host:port address") from None
    token = o.get("token")
    token = token if isinstance(token, dict) else {}
    value = _str(token.get("value"))
    if value == "":
        raise TLSBundleError("the bundle has no token")
    try:
        check_token(value)
    except ValueError as err:
        raise TLSBundleError(str(err)) from None
    ca_pem = _str(o.get("ca_pem"))
    cert_pem = _str(o.get("cert_pem"))
    key_pem = _str(o.get("key_pem"))
    if not _ca_certificates(ca_pem):
        raise TLSBundleError("the bundle has no valid CA certificate")
    leaf = _client_leaf(cert_pem, key_pem)
    inner = token.get("token")
    token_id = _str(inner.get("id")) if isinstance(inner, dict) else ""
    for uri in leaf.uris:
        if uri.startswith(_TOKEN_URI_PREFIX) and uri[len(_TOKEN_URI_PREFIX) :] != token_id:
            raise TLSBundleError("the client certificate of the bundle is for another token")
    return TLSBundle(
        host=host,
        token=value,
        token_id=token_id,
        ca_pem=ca_pem,
        cert_pem=cert_pem,
        key_pem=key_pem,
        not_after=leaf.not_after,
        raw=o,
    )


def read_tls_bundle(path: str | os.PathLike[str], now: datetime.datetime | None = None) -> TLSBundle:
    """Read and check a client bundle file.

    The file must be a regular file of at most 64 KiB. On Linux and macOS,
    other users must have no access to it (as ssh does for a private key):
    the bundle has a private key and a token. A client certificate that
    has expired is refused. now is the time of that check, with a time
    zone; the default is the current time. The message of an error never
    has the key or the token.
    """
    if now is not None and now.utcoffset() is None:
        raise ValueError("now must have a time zone, for example datetime.UTC")
    p = os.fspath(path)
    try:
        before = os.stat(p)
    except OSError as err:
        raise TLSBundleError(f"read the TLS bundle: {err.strerror or err}") from None
    if not stat.S_ISREG(before.st_mode):
        raise TLSBundleError(f"the TLS bundle {p} is not a regular file")
    # O_NONBLOCK: the open does not wait when another program put a FIFO
    # in place of the file after the stat.
    flags = os.O_RDONLY | getattr(os, "O_NONBLOCK", 0) | getattr(os, "O_CLOEXEC", 0) | getattr(os, "O_BINARY", 0)
    try:
        fd = os.open(p, flags)
    except OSError as err:
        raise TLSBundleError(f"read the TLS bundle: {err.strerror or err}") from None
    with open(fd, "rb", buffering=0) as f:
        st = os.fstat(f.fileno())
        if not stat.S_ISREG(st.st_mode) or st.st_dev != before.st_dev or st.st_ino != before.st_ino:
            raise TLSBundleError(f"the TLS bundle {p} changed while the client opened it")
        if sys.platform != "win32" and st.st_mode & 0o077:
            raise TLSBundleError(
                f"the TLS bundle {p}: other users can have access to the file "
                f"(mode {st.st_mode & 0o777:04o}); run chmod 600 on it"
            )
        data = _read_limited(f, MAX_TLS_BUNDLE_SIZE + 1)
    try:
        b = parse_tls_bundle(data)
    except TLSBundleError as err:
        raise TLSBundleError(f"the TLS bundle {p}: {err}") from None
    when = now or datetime.datetime.now(datetime.UTC)
    if when > b.not_after:
        stamp = b.not_after.strftime("%Y-%m-%dT%H:%M:%SZ")
        raise TLSBundleError(
            f"the client certificate of the TLS bundle {p} expired at {stamp}; make a new bundle on the server"
        )
    return b


def _read_limited(f: Any, limit: int) -> bytes:
    chunks: list[bytes] = []
    n = 0
    while n < limit:
        chunk = f.read(limit - n)
        if not chunk:
            break
        chunks.append(chunk)
        n += len(chunk)
    return b"".join(chunks)


def _ca_certificates(pem: str) -> list[bytes]:
    # Return the valid certificates in the PEM text, as Go's
    # CertPool.AppendCertsFromPEM reads them: a certificate that is not
    # valid is left out.
    out: list[bytes] = []
    for der in pem_blocks(pem, "CERTIFICATE"):
        try:
            parse_certificate(der)
            ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT).load_verify_locations(cadata=der)
        except (CertificateError, ssl.SSLError, ValueError):
            continue
        out.append(der)
    return out


def _bad_key() -> NoReturn:
    raise TLSBundleError("the client certificate or its key is not valid")


def _client_leaf(cert_pem: str, key_pem: str) -> Any:
    # Check the client certificate and its key, as Go's tls.X509KeyPair
    # does, and return the fields of the first certificate.
    blocks = pem_blocks(cert_pem, "CERTIFICATE")
    if not blocks:
        _bad_key()
    try:
        leaf = parse_certificate(blocks[0])
    except CertificateError:
        _bad_key()
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    try:
        _load_cert_chain(ctx, cert_pem, key_pem)
    except TLSBundleError:
        raise
    except (ssl.SSLError, OSError, ValueError):
        _bad_key()
    return leaf


def _no_password() -> bytes:
    raise TLSBundleError("the private key has a password; use a key with no password")


@contextlib.contextmanager
def _private_files(cert_pem: str, key_pem: str) -> Iterator[tuple[str, str]]:
    # Give the certificate and the key to OpenSSL as files, because the ssl
    # module cannot read them from memory. On Linux, the files are memory
    # files that no other process can open. On other systems, they are in a
    # new private temporary folder, and they go away at once.
    memfd = getattr(os, "memfd_create", None)
    if memfd is not None and os.path.isdir("/proc/self/fd"):
        fds: list[int] = []
        try:
            for text in (cert_pem, key_pem):
                fd = memfd("sandpit-tls", getattr(os, "MFD_CLOEXEC", 1))
                fds.append(fd)
                os.write(fd, text.encode("utf-8"))
            yield f"/proc/self/fd/{fds[0]}", f"/proc/self/fd/{fds[1]}"
        finally:
            for fd in fds:
                os.close(fd)
        return
    d = tempfile.mkdtemp(prefix="sandpit-tls-")
    try:
        paths = []
        for name, text in (("cert.pem", cert_pem), ("key.pem", key_pem)):
            path = os.path.join(d, name)
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_BINARY", 0), 0o600)
            with os.fdopen(fd, "wb") as out:
                out.write(text.encode("utf-8"))
            paths.append(path)
        yield paths[0], paths[1]
    finally:
        shutil.rmtree(d, ignore_errors=True)


def _load_cert_chain(ctx: ssl.SSLContext, cert_pem: str, key_pem: str) -> None:
    with _private_files(cert_pem, key_pem) as (cert_path, key_path):
        ctx.load_cert_chain(cert_path, key_path, password=_no_password)


def check_tls_options(t: TLSOptions) -> None:
    """Check TLS settings that the caller gave.

    The client certificate and the key must match, and the CA
    certificates must be valid.
    """
    if not t.cert or not t.key:
        raise TLSBundleError("the TLS settings have no client certificate: the daemon asks for one")
    _client_leaf(t.cert, t.key)
    if t.ca is not None:
        pems = [t.ca] if isinstance(t.ca, str) else list(t.ca)
        if not pems or any(not _ca_certificates(p) for p in pems):
            raise TLSBundleError("the TLS settings have a CA certificate that is not valid")


def ssl_context(t: TLSOptions) -> ssl.SSLContext:
    """Return the SSL context of the TLS settings t.

    The context uses TLS 1.3 only, sends the client certificate and checks
    the server certificate and its name.
    """
    check_tls_options(t)
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    ctx.minimum_version = ssl.TLSVersion.TLSv1_3
    ctx.maximum_version = ssl.TLSVersion.TLSv1_3
    ctx.verify_mode = ssl.CERT_REQUIRED
    ctx.check_hostname = True
    if t.ca is None:
        ctx.load_default_certs(ssl.Purpose.SERVER_AUTH)
    else:
        pems = [t.ca] if isinstance(t.ca, str) else list(t.ca)
        for p in pems:
            for der in _ca_certificates(p):
                ctx.load_verify_locations(cadata=der)
    try:
        _load_cert_chain(ctx, t.cert, t.key)
    except TLSBundleError:
        raise
    except (ssl.SSLError, OSError, ValueError):
        _bad_key()
    return ctx
