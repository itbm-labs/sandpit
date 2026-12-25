"""Read and check the host value of a daemon.

The rules are the rules of the Go SDK (parseHost in pkg/client/client.go).
So the CLI, the Go SDK, the TypeScript SDK and this SDK accept the same
values and run ssh with the same arguments.
"""

from __future__ import annotations

import re
import sys
from dataclasses import dataclass
from typing import Literal

from .errors import HostError
from .text import clean_text, go_quote, trim_space

__all__ = [
    "PIPE_PREFIX",
    "DaemonHost",
    "HostKind",
    "dial_stdio_args",
    "format_host",
    "is_remote_host",
    "parse_host",
    "parse_pipe_host",
    "ssh_args",
    "ssh_command_args",
]

HostKind = Literal["local", "ssh", "tcp"]
"""The transport of a daemon host."""


@dataclass(frozen=True)
class DaemonHost:
    """A host value that parse_host checked."""

    kind: HostKind
    """The transport: "local" for a Unix socket or a named pipe on Windows,
    "ssh" for ssh and ``sandpit system dial-stdio``, and "tcp" for mutual TLS."""
    socket: str = ""
    """The path of the local socket or the name of the named pipe ("local"),
    or the path of the remote socket on the server ("ssh"; "" for the
    default). "" for "tcp"."""
    user: str = ""
    """The SSH user, or "" for the default of ssh."""
    hostname: str = ""
    """The server ("ssh" and "tcp"), with no brackets for an IPv6 address."""
    port: str = ""
    """The port: "" for the default of ssh, and always set for "tcp"."""


PIPE_PREFIX = "\\\\.\\pipe\\"
"""The prefix of the named pipes of the local computer on Windows."""

# The limits of the parts of a remote host value.
_MAX_HOST_VALUE = 2048
_MAX_HOSTNAME = 253
_MAX_SSH_USER = 128
_MAX_REMOTE_PATH = 512

# The longest named pipe name that Windows accepts, with the \\.\pipe\ part.
_MAX_PIPE_NAME = 256

_SSH_FORM = "ssh://[user@]host[:port][/socket]"
_TCP_FORM = "tcp://host:port"

_HOSTNAME_RE = re.compile(r"[A-Za-z0-9._-]+")
_SSH_USER_RE = re.compile(r"[A-Za-z0-9._+-]+")
_SHELL_SAFE_RE = re.compile(r"[A-Za-z0-9._/+,:=@-]*")
_PORT_RE = re.compile(r":[0-9]*")
_DIGITS_RE = re.compile(r"[0-9]+")
_ALNUM = frozenset("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")
_HEX = frozenset("0123456789ABCDEFabcdef")


def _utf8_len(s: str) -> int:
    return len(s.encode("utf-8", "surrogatepass"))


def is_remote_host(host: str) -> bool:
    """Tell if a host value selects a remote daemon: an ssh:// or a tcp:// host.

    It does not check the rest of the value.
    """
    h = trim_space(host)
    return h.startswith(("ssh://", "tcp://"))


def parse_host(host: str, *, platform: str | None = None) -> DaemonHost:
    """Check a host value that is not empty, as the Go SDK reads it.

    - ``unix:///path/to/sandpitd.sock`` and ``/path/to/sandpitd.sock``
      select a Unix socket.
    - On Windows, ``npipe:////./pipe/NAME`` and ``npipe://./pipe/NAME``
      select the named pipe ``\\\\.\\pipe\\NAME``.
    - ``ssh://[user@]host[:port][/socket]`` selects a remote daemon over
      SSH. A user or a host that starts with "-" is refused, and the socket
      must be an absolute path with only letters, digits and "._/+,:=@-".
    - ``tcp://host:port`` selects a remote daemon over mutual TLS 1.3.

    platform is the system whose rules apply, for example "win32". The
    default is sys.platform. It raises a HostError for a value that is not
    valid. An empty value selects the local daemon: use resolve_host for it.
    """
    h = trim_space(host)
    plat = platform if platform is not None else sys.platform
    if h == "":
        raise HostError("the host is empty; use resolve_host for the local daemon")
    if h.startswith("ssh://"):
        return _parse_ssh_host(h)
    if h.startswith("tcp://"):
        return parse_tcp_host(h)
    if h.startswith("unix://"):
        s = h[len("unix://") :]
        if not s.startswith("/"):
            raise HostError(f"bad host {go_quote(host)}: use unix:///absolute/path")
        return DaemonHost("local", socket=s)
    if h.startswith("/"):
        return DaemonHost("local", socket=h)
    if h.startswith("npipe://"):
        try:
            name = parse_pipe_host(h)
        except HostError as err:
            raise HostError(f"bad host {go_quote(host)}: {err}") from None
        if plat != "win32":
            raise HostError(
                f"bad host {go_quote(host)}: a named pipe (npipe://) works only on Windows; use unix:///path"
            )
        return DaemonHost("local", socket=name)
    raise HostError(
        f"bad host {_host_for_message(h)}: unknown daemon host scheme; use unix://, npipe://, ssh:// or tcp:// "
        f"(unix:///path, npipe:////./pipe/NAME on Windows, {_SSH_FORM}, {_TCP_FORM})",
        unknown_scheme=True,
    )


def parse_pipe_host(h: str) -> str:
    """Read a named pipe host of the local computer.

    The forms are ``npipe:////./pipe/NAME`` (the form of Docker) and
    ``npipe://./pipe/NAME``. It returns the pipe name ``\\\\.\\pipe\\NAME``.
    NAME must not be empty and must not have a slash, a backslash or a
    control character. A pipe on another computer is refused: the daemon
    refuses remote clients.
    """
    if not h.startswith("npipe:"):
        raise HostError("not a named pipe host")
    rest = h[len("npipe:") :]
    if rest.startswith("////./pipe/"):
        rest = rest[len("////./pipe/") :]
    elif rest.startswith("//./pipe/"):
        rest = rest[len("//./pipe/") :]
    else:
        raise HostError("use npipe:////./pipe/NAME or npipe://./pipe/NAME; only a pipe on this computer works")
    if rest == "":
        raise HostError("the pipe name is empty")
    for ch in rest:
        c = ord(ch)
        if ch in "/\\" or c < 0x20 or c == 0x7F:
            raise HostError("the pipe name must not have a slash, a backslash or a control character")
    name = PIPE_PREFIX + rest
    if _utf8_len(name) > _MAX_PIPE_NAME:
        raise HostError(f"the pipe name is longer than {_MAX_PIPE_NAME} characters")
    return name


def format_host(h: DaemonHost) -> str:
    """Return the normal form of a host.

    For example "unix:///run/user/1000/sandpit/sandpitd.sock",
    "ssh://me@server" or "tcp://server:7443". It never has a password.
    """
    if h.kind == "ssh":
        user = h.user + "@" if h.user else ""
        return "ssh://" + user + url_host(h.hostname, h.port) + h.socket
    if h.kind == "tcp":
        return "tcp://" + url_host(h.hostname, h.port)
    n = len(PIPE_PREFIX)
    if len(h.socket) > n and h.socket[:n].lower() == PIPE_PREFIX:
        return "npipe:////./pipe/" + h.socket[n:]
    return "unix://" + h.socket


def ssh_args(h: DaemonHost, *remote: str) -> list[str]:
    """Return the arguments of ssh that run the words of remote on the server of an ssh:// host.

    The form is ``-o BatchMode=yes [-p PORT] -- [user@]host remote...``.
    Run them with the path of ssh as an argument list, never with a shell.
    """
    if h.kind != "ssh":
        raise HostError("not an ssh:// host")
    args = ["-o", "BatchMode=yes"]
    if h.port:
        args += ["-p", h.port]
    dest = f"{h.user}@{h.hostname}" if h.user else h.hostname
    args += ["--", dest, *remote]
    return args


def dial_stdio_args(h: DaemonHost) -> list[str]:
    """Return the arguments of ssh for one connection to the daemon of an ssh:// host.

    The form is ``-o BatchMode=yes [-p PORT] -- [user@]host sandpit system
    dial-stdio [--socket PATH]``.
    """
    remote = ["sandpit", "system", "dial-stdio"]
    if h.socket:
        remote += ["--socket", h.socket]
    return ssh_args(h, *remote)


def ssh_command_args(host: str, *remote: str) -> list[str]:
    """Return the arguments that the SDK gives to ssh for an ssh:// host.

    The words of remote are the command on the server. ssh joins the words
    with spaces, and a shell on the server reads them. So each word must be
    one or more letters, digits or the characters "._/+,:=@-", and the
    first word must not start with "-".
    """
    h = parse_host(host)
    if h.kind != "ssh":
        raise HostError("not an ssh:// host")
    if not remote or remote[0].startswith("-"):
        raise HostError("the remote command must start with a program name")
    for w in remote:
        if w == "" or not _shell_safe(w):
            raise HostError(
                "a word of the remote command has a character that a shell can change; "
                "use only letters, digits and ._/+,:=@-"
            )
    return ssh_args(h, *remote)


@dataclass
class _RemoteURL:
    # The parts of an ssh:// or a tcp:// value, as Go's net/url reads them.
    has_user: bool
    username: str
    has_password: bool
    # host is the host and the port, as in url.URL.Host.
    host: str
    hostname: str
    port: str
    # path is the path with its %XX escapes decoded.
    path: str


class _URLSyntaxError(Exception):
    pass


def _host_error(scheme: str, message: str) -> HostError:
    return HostError(f"bad {scheme} host: {message}")


def _parse_remote_url(h: str, scheme: str, form: str) -> _RemoteURL:
    # Parse an ssh:// or a tcp:// value. Refuse the parts that no remote
    # host has. The errors never have the value, because it can have a
    # password.
    if _utf8_len(h) > _MAX_HOST_VALUE:
        raise _host_error(scheme, f"the value is longer than {_MAX_HOST_VALUE} bytes")
    for ch in h:
        c = ord(ch)
        if c <= 0x20 or c >= 0x7F:
            raise _host_error(scheme, f"the value must have only visible ASCII characters; use {form}")
    # The value starts with the scheme and "//". The authority ends at the
    # first "/", and the query and the fragment are refused below.
    rest = h[len(scheme) :]
    end = next((i for i, ch in enumerate(rest) if ch in "?#"), -1)
    has_query = end >= 0
    hash_at = rest.find("#")
    if has_query:
        rest = rest[:end]
    try:
        u = _parse_authority_and_path(rest)
        if hash_at >= 0:
            # Go's url.Parse decodes the fragment, so a bad escape there
            # makes the whole value not valid.
            _unescape(h[len(scheme) + hash_at + 1 :])
    except _URLSyntaxError:
        raise _host_error(scheme, f"the value is not a valid URL; use {form}") from None
    if has_query:
        raise _host_error(scheme, f"the value must not have a query or a fragment; use {form}")
    if u.host == "" or u.hostname == "":
        raise _host_error(scheme, f"the value has no host name; use {form}")
    if u.host.endswith(":"):
        raise _host_error(scheme, f"the port is empty; use {form}")
    return u


def _parse_authority_and_path(rest: str) -> _RemoteURL:
    # Read "authority[/path]" as Go's url.Parse does.
    slash = rest.find("/")
    authority = rest[:slash] if slash >= 0 else rest
    raw_path = rest[slash:] if slash >= 0 else ""
    at = authority.rfind("@")
    has_user = False
    username = ""
    has_password = False
    raw_host = authority
    if at >= 0:
        userinfo = authority[:at]
        raw_host = authority[at + 1 :]
        if not _valid_userinfo(userinfo):
            raise _URLSyntaxError
        has_user = True
        colon = userinfo.find(":")
        if colon < 0:
            username = _unescape(userinfo)
        else:
            username = _unescape(userinfo[:colon])
            _unescape(userinfo[colon + 1 :])
            has_password = True
    host = _parse_url_host(raw_host)
    hostname, port = _split_host_port(host)
    return _RemoteURL(has_user, username, has_password, host, hostname, port, _unescape(raw_path))


def _valid_userinfo(s: str) -> bool:
    # The check of Go's net/url for the user information.
    return all(ch in _ALNUM or ch in "-._:~!$&'()*+,;=%@" for ch in s)


def _hex_value(c: str) -> int:
    if "0" <= c <= "9":
        return ord(c) - 48
    if "a" <= c <= "f":
        return ord(c) - 87
    if "A" <= c <= "F":
        return ord(c) - 55
    return -1


def _unescape(s: str) -> str:
    # Decode the %XX escapes of a user name or a path, as Go's net/url
    # does. A byte that is not ASCII becomes U+FFFD, which no check of this
    # module accepts.
    if "%" not in s:
        return s
    out: list[str] = []
    i = 0
    while i < len(s):
        if s[i] != "%":
            out.append(s[i])
            i += 1
            continue
        if i + 2 >= len(s) or s[i + 1] not in _HEX or s[i + 2] not in _HEX:
            raise _URLSyntaxError
        b = int(s[i + 1 : i + 3], 16)
        out.append(chr(b) if b < 0x80 else "\ufffd")
        i += 3
    return "".join(out)


def _valid_optional_port(port: str) -> bool:
    # Tell if port is "" or ":" with digits only.
    return port == "" or _PORT_RE.fullmatch(port) is not None


# The characters that Go's net/url accepts in a host, other than letters
# and digits.
_HOST_CHARS = frozenset("-_.~!$&'()*+,;=:[]<>\"")


def _host_escape(b: int) -> bool:
    # Tell if Go's net/url must escape the byte b in a host.
    if b >= 0x80:
        return True
    c = chr(b)
    return not (c in _ALNUM or c in _HOST_CHARS)


def _unescape_host(s: str, zone: bool) -> str:
    # Decode a host or the zone of an IPv6 address, with the rules of Go's
    # net/url. In a host, an escape is allowed only for a byte that is not
    # ASCII, or for "%25". A byte that is not ASCII becomes U+FFFD, which
    # no check of this module accepts.
    out: list[str] = []
    i = 0
    while i < len(s):
        if s[i] != "%":
            if _host_escape(ord(s[i])):
                raise _URLSyntaxError
            out.append(s[i])
            i += 1
            continue
        if i + 2 >= len(s) or s[i + 1] not in _HEX or s[i + 2] not in _HEX:
            raise _URLSyntaxError
        escape = s[i : i + 3]
        b = int(s[i + 1 : i + 3], 16)
        if not zone and _hex_value(s[i + 1]) < 8 and escape != "%25":
            raise _URLSyntaxError
        if zone and escape != "%25" and b != 0x20 and _host_escape(b):
            raise _URLSyntaxError
        out.append(chr(b) if b < 0x80 else "\ufffd")
        i += 3
    return "".join(out)


def _parse_url_host(host: str) -> str:
    # Check the host and the port of a URL and decode them, as Go's net/url
    # does. Only an IPv6 address, with or without a zone, can be in
    # brackets.
    open_at = host.rfind("[")
    if open_at > 0:
        raise _URLSyntaxError
    if open_at == 0:
        close = host.rfind("]")
        if close < 0:
            raise _URLSyntaxError
        colon_port = host[close + 1 :]
        if not _valid_optional_port(colon_port):
            raise _URLSyntaxError
        inner = host[1:close]
        zone = inner.find("%25")
        if zone >= 0:
            name = _unescape_host(inner[:zone], False) + _unescape_host(inner[zone:], True)
        else:
            name = _unescape_host(inner, False)
        if not _is_ip_literal(name):
            raise _URLSyntaxError
        return "[" + name + "]" + colon_port
    if ":" in host:
        # Go accepts more than one colon for schemes other than http and
        # https, and then the port starts at the last colon.
        colon = host.rfind(":")
        if not _valid_optional_port(host[colon:]):
            raise _URLSyntaxError
    return _unescape_host(host, False)


def _split_host_port(host_port: str) -> tuple[str, str]:
    # Split the Host of a URL into the host name, with no brackets, and the
    # port, as url.URL.Hostname and url.URL.Port do.
    host = host_port
    port = ""
    colon = host.rfind(":")
    if colon >= 0 and _valid_optional_port(host[colon:]):
        port = host[colon + 1 :]
        host = host[:colon]
    if host.startswith("[") and host.endswith("]"):
        host = host[1:-1]
    return host, port


def _parse_ssh_host(h: str) -> DaemonHost:
    # Read ssh://[user@]host[:port][/socket].
    scheme = "ssh://"
    u = _parse_remote_url(h, scheme, _SSH_FORM)
    user = ""
    if u.has_user:
        if u.has_password:
            raise _host_error(scheme, "the value must not have a password; ssh uses your SSH key")
        user = u.username
        if not _valid_ssh_user(user):
            raise _host_error(
                scheme,
                f"the user must be 1 to {_MAX_SSH_USER} letters, digits or ._+- characters, and must not start with -",
            )
    hostname = _check_hostname(u, scheme)
    port = u.port
    if port and not _valid_port(port):
        raise _host_error(scheme, "the port must be a number from 1 to 65535")
    socket = ""
    if u.path not in ("", "/"):
        if not _valid_remote_path(u.path):
            raise _host_error(
                scheme,
                f"the socket must be an absolute path of at most {_MAX_REMOTE_PATH} bytes "
                "with only letters, digits and ._/+,:=@- characters",
            )
        socket = u.path
    return DaemonHost("ssh", socket=socket, user=user, hostname=hostname, port=port)


def parse_tcp_host(h: str) -> DaemonHost:
    """Read a tcp://host:port value."""
    scheme = "tcp://"
    u = _parse_remote_url(h, scheme, _TCP_FORM)
    if u.has_user:
        raise _host_error(scheme, "the value must not have a user; the client certificate and the token identify you")
    if u.path not in ("", "/"):
        raise _host_error(scheme, f"the value must not have a path; use {_TCP_FORM}")
    hostname = _check_hostname(u, scheme)
    port = u.port
    if port == "":
        raise _host_error(scheme, f"the value has no port; use {_TCP_FORM}")
    if not _valid_port(port):
        raise _host_error(scheme, "the port must be a number from 1 to 65535")
    return DaemonHost("tcp", hostname=hostname, port=port)


def _check_hostname(u: _RemoteURL, scheme: str) -> str:
    # Check the host name of a remote host: a DNS name, a name from the
    # configuration of ssh, an IPv4 address or an IPv6 address in
    # brackets. A name that starts with "-" is refused, because ssh can
    # read it as an option.
    name = u.hostname
    if u.host.startswith("["):
        if not is_ipv6(name):
            raise _host_error(scheme, "the address in brackets must be an IPv6 address with no zone")
        return name
    bad = (
        f"the host name must be 1 to {_MAX_HOSTNAME} letters, digits or ._- characters, and must not start with - or ."
    )
    if len(name) > _MAX_HOSTNAME or name[:1] in ("-", "."):
        raise _host_error(scheme, bad)
    if _HOSTNAME_RE.fullmatch(name) is None:
        raise _host_error(scheme, bad)
    return name


def _valid_ssh_user(s: str) -> bool:
    return s != "" and len(s) <= _MAX_SSH_USER and s[0] != "-" and _SSH_USER_RE.fullmatch(s) is not None


def _valid_port(s: str) -> bool:
    if s == "" or len(s) > 5 or s[0] == "0" or _DIGITS_RE.fullmatch(s) is None:
        return False
    return 1 <= int(s) <= 65535


def _valid_remote_path(p: str) -> bool:
    # Check the path of the remote socket. ssh gives it to a shell on the
    # server, so it has only characters that a shell does not change.
    return p.startswith("/") and _utf8_len(p) <= _MAX_REMOTE_PATH and _shell_safe(p)


def _shell_safe(s: str) -> bool:
    # Tell if a shell on the server reads s as one word with no change:
    # letters, digits and ._/+,:=@- only.
    return _SHELL_SAFE_RE.fullmatch(s) is not None


def _first_sep(s: str) -> int:
    for i, ch in enumerate(s):
        if ch in ".:%":
            return i
    return -1


def is_ipv6(s: str) -> bool:
    """Tell if s is an IPv6 address with no zone, with the rules of Go's netip.ParseAddr.

    An IPv4 address is not an IPv6 address.
    """
    first = _first_sep(s)
    if first < 0 or s[first] != ":":
        return False
    return _parse_ipv6(s)


def _is_ip_literal(s: str) -> bool:
    # Tell if s is an address that Go's net/url accepts in brackets: an
    # IPv6 address, with an optional zone after "%" that is not empty.
    first = _first_sep(s)
    if first < 0 or s[first] != ":":
        return False
    pct = s.find("%")
    if pct < 0:
        return _parse_ipv6(s)
    return pct < len(s) - 1 and _parse_ipv6(s[:pct])


def _parse_ipv6(text: str) -> bool:
    # The IPv6 parser of Go's netip package, with no zone.
    s = text
    ellipsis = -1
    if len(s) >= 2 and s[0] == ":" and s[1] == ":":
        ellipsis = 0
        s = s[2:]
        if s == "":
            return True
    i = 0
    while i < 16:
        off = 0
        while off < len(s):
            if _hex_value(s[off]) < 0:
                break
            if off > 3:
                return False
            off += 1
        if off == 0:
            return False
        if off < len(s) and s[off] == ".":
            if ellipsis < 0 and i != 12:
                return False
            if i + 4 > 16:
                return False
            if not _parse_ipv4_fields(s):
                return False
            s = ""
            i += 4
            break
        i += 2
        s = s[off:]
        if s == "":
            break
        if s[0] != ":" or len(s) == 1:
            return False
        s = s[1:]
        if s[0] == ":":
            if ellipsis >= 0:
                return False
            ellipsis = i
            s = s[1:]
            if s == "":
                break
    if s != "":
        return False
    if i < 16:
        return ellipsis >= 0
    return ellipsis < 0


def _parse_ipv4_fields(s: str) -> bool:
    # The parser of an IPv4 address at the end of an IPv6 address in Go's
    # netip package.
    val = 0
    pos = 0
    digits = 0
    for i, c in enumerate(s):
        if "0" <= c <= "9":
            if digits == 1 and val == 0:
                return False
            val = val * 10 + (ord(c) - 48)
            digits += 1
            if val > 255:
                return False
        elif c == ".":
            if i == 0 or i == len(s) - 1 or s[i - 1] == ".":
                return False
            if pos == 3:
                return False
            pos += 1
            val = 0
            digits = 0
        else:
            return False
    return pos >= 3


def url_host(host: str, port: str) -> str:
    """Return host[:port], with brackets for an IPv6 address."""
    h = f"[{host}]" if ":" in host else host
    return h if port == "" else f"{h}:{port}"


def _host_for_message(h: str) -> str:
    # Quote a host value of an unknown form for an error message. A value
    # with an "@" can have a password, so the message leaves it out.
    if "@" in h:
        return "value"
    return go_quote(clean_text(h, 200))
