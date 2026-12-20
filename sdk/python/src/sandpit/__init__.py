"""The Python SDK of the Sandpit daemon API.

Make a client with Client (or AsyncClient for asyncio and trio), or with
Client.from_env for the host in SANDPIT_HOST::

    from sandpit import Client

    with Client.from_env() as c:
        op = c.create_sandbox({"agent": "claude", "workspace": "/home/me/project"})
        op = c.wait(op.id)

The local daemon listens on a Unix socket (a named pipe on Windows). The
SDK sends nothing to the socket before it checks that the process on it is
the daemon of this user. A tcp:// host uses mutual TLS 1.3 and a token.
"""

from ._open_enums import is_known, open_enums
from ._version import __version__
from .client import DEFAULT_MAX_PATCH_BYTES, AsyncByteStream, AsyncClient, ByteStream, Client, Env, RawClient
from .errors import (
    Code,
    ForeignDaemonError,
    HostError,
    Reason,
    RequestError,
    SandpitError,
    SDKError,
    TLSBundleError,
    UnreachableError,
    UnsafeDirError,
    code_for_status,
    error_from_answer,
    error_from_operation,
    is_conflict,
    is_forbidden,
    is_not_found,
    is_not_implemented,
    is_unauthenticated,
    is_unreachable,
    status_for_code,
)
from .host import (
    PIPE_PREFIX,
    DaemonHost,
    dial_stdio_args,
    format_host,
    is_remote_host,
    parse_host,
    parse_pipe_host,
    ssh_args,
    ssh_command_args,
)
from .paths import (
    PathEnv,
    check_runtime_dir,
    current_user_sid,
    default_socket,
    go_to_lower,
    pipe_name,
    runtime_dir,
    windows_clean,
    windows_runtime_dir,
)
from .peercred import PeerCred, check_daemon_peer, peer_credentials
from .text import clean_lines, clean_text, go_quote, trim_space
from .tls import (
    MAX_TLS_BUNDLE_SIZE,
    MAX_TOKEN_LENGTH,
    TLS_BUNDLE_FORMAT,
    TLSBundle,
    TLSOptions,
    check_token,
    parse_tls_bundle,
    read_tls_bundle,
    ssl_context,
)
from .transport import (
    DEFAULT_MAX_RESPONSE_BYTES,
    IDLE_TIMEOUT,
    LOCAL_BASE_URL,
    LOCAL_DIAL_TIMEOUT,
    MAX_ERROR_BODY,
    MAX_RESPONSE_BYTES_EXTENSION,
    TLS_DIAL_TIMEOUT,
    AsyncDaemonTransport,
    DaemonTransport,
    base_url,
    is_browser_header,
    resolve_host,
)

open_enums()

__all__ = [
    "DEFAULT_MAX_PATCH_BYTES",
    "DEFAULT_MAX_RESPONSE_BYTES",
    "IDLE_TIMEOUT",
    "LOCAL_BASE_URL",
    "LOCAL_DIAL_TIMEOUT",
    "MAX_ERROR_BODY",
    "MAX_RESPONSE_BYTES_EXTENSION",
    "MAX_TLS_BUNDLE_SIZE",
    "MAX_TOKEN_LENGTH",
    "PIPE_PREFIX",
    "TLS_BUNDLE_FORMAT",
    "TLS_DIAL_TIMEOUT",
    "AsyncByteStream",
    "AsyncClient",
    "AsyncDaemonTransport",
    "ByteStream",
    "Client",
    "Code",
    "DaemonHost",
    "DaemonTransport",
    "Env",
    "ForeignDaemonError",
    "HostError",
    "PathEnv",
    "PeerCred",
    "RawClient",
    "Reason",
    "RequestError",
    "SDKError",
    "SandpitError",
    "TLSBundle",
    "TLSBundleError",
    "TLSOptions",
    "UnreachableError",
    "UnsafeDirError",
    "__version__",
    "base_url",
    "check_daemon_peer",
    "check_runtime_dir",
    "check_token",
    "clean_lines",
    "clean_text",
    "code_for_status",
    "current_user_sid",
    "default_socket",
    "dial_stdio_args",
    "error_from_answer",
    "error_from_operation",
    "format_host",
    "go_quote",
    "go_to_lower",
    "is_browser_header",
    "is_conflict",
    "is_forbidden",
    "is_known",
    "is_not_found",
    "is_not_implemented",
    "is_remote_host",
    "is_unauthenticated",
    "is_unreachable",
    "parse_host",
    "parse_pipe_host",
    "parse_tls_bundle",
    "peer_credentials",
    "pipe_name",
    "read_tls_bundle",
    "resolve_host",
    "runtime_dir",
    "ssh_args",
    "ssh_command_args",
    "ssl_context",
    "status_for_code",
    "trim_space",
    "windows_clean",
    "windows_runtime_dir",
]
