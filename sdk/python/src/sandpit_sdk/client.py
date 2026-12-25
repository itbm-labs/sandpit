"""The clients of the daemon API: Client and AsyncClient.

Each client has a typed helper for each JSON operation. The helpers follow
the helpers of the Go SDK (pkg/client) and of the TypeScript SDK.
"""

from __future__ import annotations

import dataclasses
import datetime
import json
import os
import secrets
import tarfile
import time
from collections.abc import AsyncIterable, AsyncIterator, Awaitable, Callable, Iterable, Iterator, Mapping, Sequence
from types import TracebackType
from typing import IO, Any, Final, Self, TypeVar

import anyio
import anyio.to_thread
import attrs
import httpx2

from . import _ops, _ws
from ._generated.api.execs import attach_exec as _attach_exec
from ._generated.api.ports import connect_sandbox_port as _connect_port
from ._generated.api.sandboxes import connect_sandbox_display as _connect_display
from ._generated.api.sandboxes import connect_sandbox_ssh as _connect_ssh
from ._generated.client import Client as GeneratedClient
from ._generated.models import (
    AgentAdd,
    AgentInfo,
    Approval,
    ApprovalAnswer,
    Budget,
    BudgetStatus,
    BuildCacheClear,
    Checkpoint,
    CheckpointCreate,
    CheckpointDiff,
    CheckpointPart,
    CheckpointRestore,
    CustomSecretSpec,
    DaemonSettings,
    DaemonSettingsUpdate,
    DiskUsage,
    DriverPlugin,
    EventSink,
    EventSinkCredential,
    Exec,
    ExecCreate,
    GuardAlert,
    GuardChange,
    Health,
    HistoryEntry,
    HostMount,
    Kit,
    KitGrant,
    KitGrantRequest,
    KitInspection,
    KitInspectRequest,
    McpLoginRequest,
    McpServer,
    McpServerSpec,
    ModelCheck,
    ModelCheckResult,
    NetworkConnection,
    NetworkRecord,
    Operation,
    OrgPolicy,
    PackageCache,
    Policy,
    PolicyCheckRequest,
    PolicyCheckResult,
    PolicyGroup,
    PolicyRule,
    PolicyRuleCreate,
    PolicyUpdate,
    Port,
    ReloadResult,
    RemoteAccess,
    ReviewApply,
    ReviewApplyResult,
    ReviewDiff,
    ReviewExpect,
    Sandbox,
    SandboxBranch,
    SandboxBranchCreate,
    SandboxBundleManifest,
    SandboxCreate,
    SandboxDisplay,
    SandboxFork,
    SandboxImportCheck,
    SandboxImportPlan,
    SandboxKit,
    SandboxMcp,
    SandboxRecreate,
    SandboxUpdate,
    Secret,
    SecretHelper,
    SecretHelperKey,
    SecretHelperRef,
    SecretLoginRequest,
    SecretVerification,
    Service,
    SettingsChange,
    SettingsChangeResult,
    SettingsList,
    Skill,
    SSHEndpoint,
    SystemInfo,
    Task,
    TaskCreate,
    TaskPick,
    Template,
    TemplatePruneResult,
    TemplateSave,
    TLSClientBundle,
    TLSClientCreate,
    Token,
    TokenCreate,
    TokenCreated,
    UsageReport,
    Volume,
)
from ._generated.types import Unset
from ._opening import opening
from ._ops import Call
from ._version import __version__
from .attach import MAX_FRAME, AsyncAttachSession, AttachSession
from .display import MAX_DISPLAY_MESSAGE, AsyncDisplayConnection, DisplayConnection
from .errors import Code, RequestError, SandpitError, error_from_body, error_from_operation
from .events import AsyncEventStream, AsyncOCSFEventStream, EventStream, OCSFEventStream, events_request
from .files import first_header, first_header_async, get_files_request, put_files_request
from .host import DaemonHost, format_host
from .logs import AsyncLogStream, LogStream
from .paths import PathEnv
from .port import MAX_PORT_MESSAGE, AsyncPortConnection, PortConnection
from .ssh import MAX_SSH_MESSAGE, AsyncSSHConnection, SSHConnection
from .text import trim_space
from .tls import TLSOptions, check_token, read_tls_bundle, ssl_context
from .transport import (
    DEFAULT_MAX_RESPONSE_BYTES,
    LOCAL_DIAL_TIMEOUT,
    MAX_ERROR_BODY,
    MAX_RESPONSE_BYTES_EXTENSION,
    TLS_DIAL_TIMEOUT,
    AsyncDaemonTransport,
    DaemonTransport,
    base_url,
    resolve_host,
)
from .transport_ssh import DEFAULT_SSH_COMMAND, SSH_SLOT_WAIT, check_ssh_command

__all__ = [
    "DEFAULT_MAX_PATCH_BYTES",
    "AsyncByteStream",
    "AsyncClient",
    "ByteStream",
    "Client",
    "Env",
    "RawClient",
]

T = TypeVar("T")


class Env:
    """The environment variables that Client.from_env reads."""

    HOST: Final = "SANDPIT_HOST"
    """The host of the daemon. Empty selects the local daemon."""
    TOKEN: Final = "SANDPIT_TOKEN"
    """The API token."""
    TLS_BUNDLE: Final = "SANDPIT_TLS_BUNDLE"
    """The path of a client bundle file for a tcp:// host."""
    SSH_COMMAND: Final = "SANDPIT_SSH_COMMAND"
    """The path of the ssh program for an ssh:// host: one program, with no arguments."""


DEFAULT_MAX_PATCH_BYTES: Final = 64 * 1024 * 1024
"""The default limit of sandbox_patch_text, in bytes (64 MiB)."""

# The number of attempts of a request with an Idempotency-Key when the
# connection breaks, as in the Go SDK.
_MAX_ATTEMPTS = 3

# The size of the chunks that the client reads from a file to send it.
_CHUNK = 64 * 1024

Body = bytes | bytearray | memoryview | IO[bytes] | Iterable[bytes]
"""A tar stream that Client sends to the daemon: bytes, a binary file, or an iterable of bytes."""

AsyncBody = bytes | bytearray | memoryview | IO[bytes] | Iterable[bytes] | AsyncIterable[bytes]
"""A tar stream that AsyncClient sends to the daemon. A file is read in a worker thread."""


@dataclasses.dataclass(frozen=True)
class _Setup:
    # The settings that Client and AsyncClient share.
    daemon: DaemonHost
    token: str = dataclasses.field(repr=False)
    tls: Any
    servername: str | None
    headers: dict[str, str]
    timeout: httpx2.Timeout
    poll_min: float
    poll_max: float
    max_response_bytes: int
    uid: int | None
    ssh_command: str | None


def _setup(
    host: str | None,
    token: str | None,
    tls_bundle: str | os.PathLike[str] | None,
    tls: TLSOptions | None,
    user_agent: str | None,
    timeout: float | None,
    max_response_bytes: int | None,
    poll_interval: tuple[float, float] | None,
    paths: PathEnv | None,
    ssh_command: str | None,
) -> _Setup:
    if tls is not None and tls_bundle is not None:
        raise ValueError("use the tls_bundle option or the tls option, not both")
    h = resolve_host(host or "", paths)
    if h.kind == "ssh":
        check_ssh_command(ssh_command or DEFAULT_SSH_COMMAND)
    tok = token or ""
    ctx = None
    servername = None
    if h.kind == "tcp":
        opts: TLSOptions | None = None
        if tls_bundle:
            b = read_tls_bundle(tls_bundle)
            opts = b.tls_options()
            if not tok:
                tok = b.token
        elif tls is not None:
            opts = tls
        if opts is not None:
            ctx = ssl_context(opts)
            servername = opts.servername
    if tok:
        check_token(tok)
    poll_min, poll_max = 0.05, 1.0
    if poll_interval is not None:
        first, longest = poll_interval
        if first > 0:
            poll_min = first
        if longest >= poll_min and longest > 0:
            poll_max = longest
        elif poll_max < poll_min:
            poll_max = poll_min
    ua = f"sandpit-py/{__version__}" if user_agent is None else user_agent
    # identity: the transport counts the bytes of the answer, so the answer
    # must not be compressed.
    headers = {"Accept-Encoding": "identity"}
    if ua:
        headers["User-Agent"] = ua
    connect = TLS_DIAL_TIMEOUT if h.kind == "tcp" else LOCAL_DIAL_TIMEOUT
    # A request for an ssh:// host waits at most 30 seconds for one of the
    # 4 ssh processes of the client.
    pool = SSH_SLOT_WAIT if h.kind == "ssh" else timeout
    return _Setup(
        daemon=h,
        token=tok,
        tls=ctx,
        servername=servername,
        headers=headers,
        timeout=httpx2.Timeout(timeout, connect=connect, pool=pool),
        poll_min=poll_min,
        poll_max=poll_max,
        max_response_bytes=max_response_bytes
        if max_response_bytes and max_response_bytes > 0
        else DEFAULT_MAX_RESPONSE_BYTES,
        uid=paths.uid if paths else None,
        ssh_command=ssh_command or None,
    )


def _env_options(env: Mapping[str, str], kwargs: dict[str, Any]) -> dict[str, Any]:
    # Fill the options of from_env from the environment. A value in kwargs
    # replaces the value of a variable. An empty variable has no effect.
    o = dict(kwargs)
    if o.get("host") is None:
        o["host"] = env.get(Env.HOST, "")
    if o.get("token") is None:
        t = trim_space(env.get(Env.TOKEN, ""))
        if t:
            o["token"] = t
    if o.get("tls_bundle") is None and o.get("tls") is None:
        b = env.get(Env.TLS_BUNDLE, "")
        if b:
            o["tls_bundle"] = b
    if o.get("ssh_command") is None:
        cmd = env.get(Env.SSH_COMMAND, "")
        if cmd:
            o["ssh_command"] = cmd
    paths = o.get("paths")
    if paths is None or paths.env is None:
        o["paths"] = dataclasses.replace(paths or PathEnv(), env=env)
    return o


def _finish(call: Call[T], status: int, content: bytes) -> T:
    # Check the status of an answer and parse its body.
    if call.status is None:
        if not 200 <= status < 300:
            raise error_from_body(status, content)
        return call.parse(None)
    if status != call.status or not content.strip():
        # An answer with no body is not an answer of the API, as in the
        # TypeScript SDK.
        raise error_from_body(status, content)
    try:
        data = json.loads(content)
    except (ValueError, RecursionError):
        raise RequestError("the answer of the daemon is not valid JSON") from None
    try:
        return call.parse(data)
    except (KeyError, TypeError, ValueError, AttributeError):
        raise RequestError("the answer of the daemon does not match the API of this SDK") from None


def _check_path(path: str) -> None:
    if not path.startswith("/") or path.startswith("//"):
        raise ValueError("the path must start with one /, for example /v1/system/health")


def _check_segments(url: str) -> None:
    # httpx2 removes each "." and ".." part of a path, so an ID or a name
    # "." or ".." would send the request to another path: for example,
    # delete_mcp_login(scope, ".") would remove the MCP server "login".
    # An empty ID or name gives an empty part.
    path = url.split("?", 1)[0]
    for part in path.split("/")[1:]:
        if part in ("", ".", ".."):
            raise ValueError(
                'a part of the request path is empty, "." or "..": '
                "an ID or a name in the path must not have one of these values"
            )


def _port(port: int) -> int:
    if not 1 <= port <= 65535:
        raise ValueError(f"the port must be from 1 to 65535, not {port}")
    return port


# The time that one request of wait waits for a change of the operation, in
# seconds. It is shorter than the idle time after which many proxies close a
# connection (60 s).
_OPERATION_WAIT = 30


class _OperationPoll:
    # The parameters of the requests of wait, and the pauses between them, for
    # Client and AsyncClient.

    def __init__(self, ssh: bool, read_timeout: float | None, poll_min: float, poll_max: float) -> None:
        self.wait = _OPERATION_WAIT
        self.revision = 0
        self._delay = poll_min
        self._max = poll_max
        self._start = 0.0
        if ssh:
            # The client has 4 ssh connections, and a request that waits
            # would keep one of them from the other calls.
            self.wait = 0
        elif read_timeout is not None:
            self.wait = max(0, min(self.wait, int(read_timeout / 2)))

    def request(self, op_id: str) -> _ops.Call[Operation]:
        self._start = time.monotonic()
        return _ops.get_operation(op_id, self.wait, self.revision)

    def pause(self, op: Operation) -> float:
        # Returns the time to sleep before the next request, in seconds.
        # An answer with nothing new comes at the end of the wait. When it
        # comes sooner, the daemon stops: do not send requests in a loop.
        if (
            self.wait > 0
            and isinstance(op.revision, int)
            and (op.revision != self.revision or time.monotonic() - self._start >= self._delay)
        ):
            self.revision = op.revision
            return 0
        # An older daemon answers at once, and its operation has no revision.
        delay = self._delay
        self._delay = min(delay * 1.5, self._max)
        return delay


def _stream_timeout(t: httpx2.Timeout) -> httpx2.Timeout:
    # An event stream has no read time limit: the daemon can send nothing
    # for a long time.
    return httpx2.Timeout(None, connect=t.connect, pool=t.pool)


def _profile_timeout(t: httpx2.Timeout, seconds: int | None) -> httpx2.Timeout:
    # The daemon sends nothing while it records a CPU profile, 30 seconds by
    # default.
    read = None if t.read is None else t.read + (30 if seconds is None else seconds)
    return httpx2.Timeout(read, connect=t.connect, write=t.write, pool=t.pool)


def _no_body(_: Any) -> None:
    return None


def _stat_not_found(path: str) -> SandpitError:
    return SandpitError(404, Code.NOT_FOUND, f"{path}: no such file or folder in the sandbox")


def _key() -> str:
    return secrets.token_hex(16)


def _progress(op: Operation) -> str:
    return "" if isinstance(op.progress, Unset) else op.progress


def _sync_body(body: Body) -> Any:
    # Return the content of a request for a tar stream.
    if isinstance(body, str):
        raise TypeError("the body must be bytes, a binary file or an iterable of bytes, not text")
    if isinstance(body, (bytes, bytearray, memoryview)):
        return bytes(body)
    read = getattr(body, "read", None)
    if read is not None:

        def chunks() -> Iterator[bytes]:
            while True:
                data = read(_CHUNK)
                if not data:
                    return
                yield bytes(data)

        return chunks()
    if isinstance(body, Iterable):
        return body
    raise TypeError("the body must be bytes, a binary file or an iterable of bytes")


def _async_body(body: AsyncBody) -> Any:
    if isinstance(body, str):
        raise TypeError("the body must be bytes, a binary file or an iterable of bytes, not text")
    if isinstance(body, (bytes, bytearray, memoryview)):
        return bytes(body)
    if isinstance(body, AsyncIterable):
        return body
    read = getattr(body, "read", None)
    if read is not None:

        async def file_chunks() -> AsyncIterator[bytes]:
            while True:
                data = await anyio.to_thread.run_sync(read, _CHUNK)
                if not data:
                    return
                yield bytes(data)

        return file_chunks()
    if isinstance(body, Iterable):
        items = body

        async def chunks() -> AsyncIterator[bytes]:
            for data in items:
                yield bytes(data)

        return chunks()
    raise TypeError("the body must be bytes, a binary file or an iterable of bytes")


class ByteStream:
    """A stream of bytes from the daemon, for example a move bundle or a patch.

    Read it with iter_bytes or read, and close it at the end, or use it in
    a with statement. The bytes can come from a guest: they are untrusted
    data. When the daemon breaks the connection in the middle, the read
    fails with a RequestError. Do not use the data of a read that failed.
    """

    def __init__(self, response: httpx2.Response) -> None:
        self.response = response
        """The answer of the daemon. Its body is not read yet."""

    def __enter__(self) -> Self:
        return self

    def __exit__(self, *args: object) -> None:
        self.close()

    def __iter__(self) -> Iterator[bytes]:
        return self.iter_bytes()

    def iter_bytes(self, chunk_size: int | None = None) -> Iterator[bytes]:
        """Return the bytes of the stream, part by part."""
        return self.response.iter_bytes(chunk_size)

    def read(self) -> bytes:
        """Read all the bytes of the stream, with no limit."""
        return self.response.read()

    def close(self) -> None:
        """Close the stream. You can call close more than one time."""
        self.response.close()


class AsyncByteStream:
    """The async form of ByteStream."""

    def __init__(self, response: httpx2.Response) -> None:
        self.response = response
        """The answer of the daemon. Its body is not read yet."""

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(self, *args: object) -> None:
        await self.aclose()

    def __aiter__(self) -> AsyncIterator[bytes]:
        return self.aiter_bytes()

    def aiter_bytes(self, chunk_size: int | None = None) -> AsyncIterator[bytes]:
        """Return the bytes of the stream, part by part."""
        return self.response.aiter_bytes(chunk_size)

    async def aread(self) -> bytes:
        """Read all the bytes of the stream, with no limit."""
        return await self.response.aread()

    async def aclose(self) -> None:
        """Close the stream. You can call aclose more than one time."""
        await self.response.aclose()


_RAW_SETTINGS_TEXT = (
    "the raw client uses the connections and the settings of its Client: "
    "give the headers, the cookies or the timeout to each call, or set them on Client.http"
)


@attrs.define
class RawClient(GeneratedClient):
    """The client that openapi-python-client generated, on the connections of a Client.

    Use it with the functions of sandpit_sdk._generated.api. It never makes a
    connection of its own: a raw client of Client works only with the
    sync functions, and a raw client of AsyncClient only with the
    asyncio functions. with_headers, with_cookies and with_timeout are
    refused, because they change the settings of the Client, or make a
    client with no connection to the daemon.
    """

    def with_headers(self, headers: dict[str, str]) -> GeneratedClient:
        raise TypeError(_RAW_SETTINGS_TEXT)

    def with_cookies(self, cookies: dict[str, str]) -> GeneratedClient:
        raise TypeError(_RAW_SETTINGS_TEXT)

    def with_timeout(self, timeout: httpx2.Timeout) -> GeneratedClient:
        raise TypeError(_RAW_SETTINGS_TEXT)

    def get_httpx_client(self) -> httpx2.Client:
        if self._client is None:
            raise TypeError("this raw client belongs to an AsyncClient: use the asyncio functions")
        return self._client

    def get_async_httpx_client(self) -> httpx2.AsyncClient:
        if self._async_client is None:
            raise TypeError("this raw client belongs to a Client: use the sync functions")
        return self._async_client


class _Common:
    # The attributes that Client and AsyncClient share.

    host: str
    """The daemon host, for example "unix:///run/user/1000/sandpit/sandpitd.sock" or "tcp://server:7443"."""
    base_url: str
    """The URL of the API with no path: "http://sandpitd" for a local socket, "https://host:port" for TLS."""
    socket: str
    """The path of the API socket, or the name of the named pipe on Windows. "" for a remote host."""
    remote: bool
    """True for a remote host (ssh:// or tcp://)."""

    def _init_common(self, s: _Setup) -> None:
        self.host = format_host(s.daemon)
        self.base_url = base_url(s.daemon)
        self.socket = s.daemon.socket if s.daemon.kind == "local" else ""
        self.remote = s.daemon.kind != "local"
        self._ssh = s.daemon.kind == "ssh"
        self._poll_min = s.poll_min
        self._poll_max = s.poll_max
        self._max = s.max_response_bytes

    def __repr__(self) -> str:
        # The text form has the host only: the client never shows its token.
        return f"{type(self).__name__}(host={self.host!r})"

    def _build(
        self, http: httpx2.Client | httpx2.AsyncClient, kwargs: dict[str, Any], limit: int | None
    ) -> httpx2.Request:
        kw = dict(kwargs)
        method = kw.pop("method")
        url = kw.pop("url")
        _check_segments(url)
        return http.build_request(method, url, extensions={MAX_RESPONSE_BYTES_EXTENSION: limit}, **kw)


class Client(_Common):
    """A client of the Sandpit daemon API.

    It does not connect until the first call, and it keeps idle
    connections for 30 seconds. Call close at the end, or use the client in
    a with statement.

    host selects the daemon. An empty value or None selects the local
    daemon. See sandpit_sdk.resolve_host for the forms. For an ssh:// host,
    the client runs the ssh program of the system for each connection, with
    the command "sandpit system dial-stdio" on the server (see
    sandpit_sdk.transport_ssh). ssh must log in with no prompt, for example
    with a key in the SSH agent.

    token is the API token. The client sends it in the Authorization
    header of each request, also on a local socket. A remote daemon
    refuses a request with no token. For a tcp:// host, the default is the
    token of the client bundle.

    tls_bundle is the path of a client bundle file (format
    sandpit-tls-client/1) for a tcp:// host. tls is the TLS settings for a
    tcp:// host. Use one of them, not both.

    user_agent is the User-Agent header. The default is
    "sandpit-py/VERSION". "" sends the default of httpx2.

    timeout is the time limit of each read and each write of a request, in
    seconds. The default is no limit, as in the Go SDK: a long request or a
    stream has no time limit. The connection has its own time limit: 5
    seconds for a local socket, and 15 seconds for TLS.

    max_response_bytes is the limit of a JSON answer. The default is 64
    MiB. poll_interval is the first and the longest interval of wait
    between two polls, in seconds. The default is (0.05, 1.0). paths is the
    environment that selects the local daemon: the platform, the
    variables, the user ID and the SID. The defaults come from this
    process.

    ssh_command is the path of the ssh program for an ssh:// host, for
    example a wrapper or a test program. It is one program with no
    arguments: the client never splits it and never runs a shell. A name
    with no path separator is looked up in PATH. The default is "ssh".

    Each helper raises a SandpitError for an error answer of the daemon,
    an UnreachableError when it cannot connect to the daemon, and a
    RequestError when the request fails after that.

    The strings of the answers can come from a guest, for example file
    paths, command output and patches. They are untrusted data: escape
    them before you show them on a terminal or in HTML.
    """

    def __init__(
        self,
        host: str | None = None,
        *,
        token: str | None = None,
        tls_bundle: str | os.PathLike[str] | None = None,
        tls: TLSOptions | None = None,
        user_agent: str | None = None,
        timeout: float | None = None,
        max_response_bytes: int | None = None,
        poll_interval: tuple[float, float] | None = None,
        paths: PathEnv | None = None,
        ssh_command: str | None = None,
    ) -> None:
        s = _setup(
            host, token, tls_bundle, tls, user_agent, timeout, max_response_bytes, poll_interval, paths, ssh_command
        )
        self._init_common(s)
        transport = DaemonTransport(
            s.daemon,
            tls=s.tls,
            token=s.token,
            uid=s.uid,
            max_response_bytes=s.max_response_bytes,
            servername=s.servername,
            ssh_command=s.ssh_command,
        )
        self._transport = transport
        self._http = httpx2.Client(
            base_url=self.base_url,
            transport=transport,
            headers=s.headers,
            timeout=s.timeout,
            follow_redirects=False,
            trust_env=False,
        )
        self.raw = RawClient(base_url=self.base_url).set_httpx_client(self._http)
        """The client that openapi-python-client generated from the API contract.

        Use it with the functions of the generated package
        sandpit_sdk._generated.api for a call that has no helper. It uses the
        connections of this client: it adds the token and the User-Agent,
        and it limits the size of the answers.
        """

    @classmethod
    def from_env(cls, env: Mapping[str, str] | None = None, **kwargs: Any) -> Self:
        """Return a client for the host in SANDPIT_HOST.

        The token comes from SANDPIT_TOKEN, the client bundle from
        SANDPIT_TLS_BUNDLE, and the ssh program from SANDPIT_SSH_COMMAND.
        A keyword argument replaces the value of a
        variable. An empty variable has no effect. With no SANDPIT_HOST,
        the client uses the local daemon. env is the environment; the
        default is os.environ.
        """
        return cls(**_env_options(os.environ if env is None else env, kwargs))

    def close(self) -> None:
        """Close the connections to the daemon. You can call close more than one time."""
        self._http.close()

    def __enter__(self) -> Self:
        return self

    def __exit__(
        self, exc_type: type[BaseException] | None, exc: BaseException | None, tb: TracebackType | None
    ) -> None:
        self.close()

    @property
    def http(self) -> httpx2.Client:
        """The httpx2 client that sends the requests to the daemon."""
        return self._http

    def request(
        self,
        method: str,
        path: str,
        *,
        max_response_bytes: int | None = DEFAULT_MAX_RESPONSE_BYTES,
        **kwargs: Any,
    ) -> httpx2.Response:
        """Send a request to the daemon and return the answer, with no check of the status.

        path is the path of the API, for example "/v1/system/health". The
        other keyword arguments go to httpx2.Client.request, for example
        params, json and headers. The client reads the body up to
        max_response_bytes (None: no limit). The client adds the token and
        the User-Agent.
        """
        _check_path(path)
        return self._http.send(self._build(self._http, {"method": method, "url": path, **kwargs}, max_response_bytes))

    def stream(self, method: str, path: str, **kwargs: Any) -> ByteStream:
        """Send a request to the daemon and return the answer as a stream, with no limit.

        The status is not checked: see ByteStream.response. Close the
        stream at the end.
        """
        _check_path(path)
        req = self._build(self._http, {"method": method, "url": path, **kwargs}, None)
        return ByteStream(self._http.send(req, stream=True))

    def _execute(self, call: Call[T]) -> T:
        resp = self._http.send(self._build(self._http, call.kwargs, self._max))
        return _finish(call, resp.status_code, resp.content)

    def _retry(self, build: Callable[[str], Call[T]], key: str | None) -> T:
        # Send a call that has an Idempotency-Key. When the connection
        # breaks, send the request again with the same key, as the Go SDK
        # does. The daemon then does the work only once.
        k = key or _key()
        attempt = 0
        while True:
            try:
                return self._execute(build(k))
            except RequestError as err:
                if attempt + 1 >= _MAX_ATTEMPTS or not err.retryable:
                    raise
            attempt += 1
            time.sleep(attempt * 0.1)

    def _open_stream(self, kwargs: dict[str, Any]) -> ByteStream:
        resp = self._http.send(self._build(self._http, kwargs, None), stream=True)
        if resp.status_code != 200:
            try:
                data = bytearray()
                for chunk in resp.iter_raw():
                    data += chunk
                    if len(data) >= MAX_ERROR_BODY:
                        break
            finally:
                resp.close()
            raise error_from_body(resp.status_code, bytes(data[:MAX_ERROR_BODY]))
        return ByteStream(resp)

    # Sandboxes and command sessions.

    def list_sandboxes(
        self,
        *,
        workspace: str | None = None,
        agent: str | None = None,
        label: Sequence[str] | None = None,
        usage: bool | None = None,
        helpers: bool | None = None,
    ) -> list[Sandbox]:
        """List the sandboxes.

        workspace, agent and label (KEY=VALUE) select the sandboxes. usage
        adds the disk and memory use. helpers also lists the helper
        sandboxes.
        """
        return self._execute(_ops.list_sandboxes(workspace, agent, label, usage, helpers))

    def get_sandbox(self, id: str) -> Sandbox:
        """Get one sandbox by ID or name."""
        return self._execute(_ops.get_sandbox(id))

    def create_sandbox(
        self, req: SandboxCreate | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that creates a sandbox. Use wait to wait for the sandbox.

        A call with an Idempotency-Key goes again, at most 3 times, when
        the connection breaks. The default key is a new random key.
        """
        return self._retry(lambda key: _ops.create_sandbox(req, key), idempotency_key)

    def start_sandbox(
        self, id: str, *, start_agent: bool | None = None, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that starts a stopped sandbox.

        With start_agent=False, the sandbox starts with no agent session.
        create_exec with agent then starts the agent, for example with
        resume or agent_args. A daemon with no agent-run in the features of
        system_info starts the agent too.
        """
        return self._retry(lambda key: _ops.start_sandbox(id, start_agent, key), idempotency_key)

    def stop_sandbox(self, id: str, *, timeout: int | None = None, idempotency_key: str | None = None) -> Operation:
        """Start the operation that stops a sandbox.

        timeout is the number of seconds before the daemon kills the
        guest. The default comes from the daemon.
        """
        return self._retry(lambda key: _ops.stop_sandbox(id, timeout, key), idempotency_key)

    def restart_sandbox(self, id: str, *, timeout: int | None = None, idempotency_key: str | None = None) -> Operation:
        """Start the operation that stops a sandbox, if it runs, and starts it again.

        The disk stays. The new run has the settings that wait in pending
        (see update_sandbox). timeout is the number of seconds before the
        daemon kills the guest. The default comes from the daemon.
        """
        return self._retry(lambda key: _ops.restart_sandbox(id, timeout, key), idempotency_key)

    def update_sandbox(self, id: str, req: SandboxUpdate | Mapping[str, Any]) -> Sandbox:
        """Change the settings of a sandbox, and return the sandbox.

        A setting that is not in req does not change. The restart policy,
        the idle timeout and auto_remove apply at once. The other settings
        apply at the next start: a sandbox that runs shows them in pending
        until it stops or starts again.
        """
        return self._execute(_ops.update_sandbox(id, req))

    def sandbox_logs(
        self, id: str, *, source: str | None = None, tail: int | None = None, follow: bool = False
    ) -> LogStream:
        """Return the output of the agent and the log of the helper process as a LogStream.

        The entries are sorted by time. The daemon keeps the logs after
        the sandbox stops. source is "agent" or "helper"; the default is
        both. tail gives only the last entries, this number of each
        source. With follow, the stream waits for new entries until the
        sandbox stops, and it has no read time limit. The messages are
        untrusted data of the sandbox. Close the stream at the end.
        """
        kw = _ops.sandbox_logs(id, source, tail, follow)
        if follow:
            kw["timeout"] = _stream_timeout(self._http.timeout)
        return LogStream(self._open_stream(kw).response)

    def remove_sandbox(self, id: str, *, force: bool = False, worktree: bool = False) -> Operation:
        """Start the operation that removes a sandbox and its disk.

        force also removes a sandbox that runs. worktree also removes the
        Git worktree that is the workspace, and its branch when Sandpit
        made it. The daemon refuses this when work is lost, also with
        force. An older daemon ignores worktree.
        """
        return self._execute(_ops.remove_sandbox(id, force, worktree))

    def check_sandbox_clone(self, id: str) -> Sandbox:
        """Count the commits and the files that only the clone of a sandbox has.

        The sandbox must be in clone mode. The daemon first gets the
        commits into the host repository, unless the setting
        clone.auto_fetch is off. The answer is the sandbox.
        """
        return self._execute(_ops.check_sandbox_clone(id))

    def recreate_sandbox(
        self, id: str, req: SandboxRecreate | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that makes a sandbox again from its template and its kits."""
        return self._retry(lambda key: _ops.recreate_sandbox(id, req, key), idempotency_key)

    def renew_lease(self, id: str, lease_id: str) -> None:
        """Start the lease time of a builder sandbox again.

        lease_id is the ID that the client gave in the create request
        (builder.lease_id). When the lease ended, the call gives a
        SandpitError with the code conflict.
        """
        self._execute(_ops.renew_lease(id, lease_id))

    def release_builder(self, id: str, lease_id: str, *, keep: bool = False) -> Operation:
        """End the lease of a builder sandbox at the end of a build.

        With keep, the builder becomes an ordinary sandbox. You do not have
        to wait for the end of the operation.
        """
        return self._execute(_ops.release_builder(id, lease_id, keep))

    def sandbox_kit(self, id: str) -> SandboxKit:
        """Get the kits of a sandbox and their state."""
        return self._execute(_ops.sandbox_kit(id))

    def sandbox_mcp(self, id: str, *, tools: bool | None = None) -> SandboxMcp:
        """Get the MCP servers of a sandbox. tools also lists the tools of each server."""
        return self._execute(_ops.sandbox_mcp(id, tools))

    def sandbox_ssh(self, id: str) -> SSHEndpoint:
        """Get the SSH endpoint of a sandbox."""
        return self._execute(_ops.sandbox_ssh(id))

    def sandbox_display(self, id: str) -> SandboxDisplay:
        """Get the display of a sandbox: the screen size, the state of the VNC server and the open viewers.

        A sandbox with no display gives enabled False and the state off.
        """
        return self._execute(_ops.sandbox_display(id))

    def export_manifest(self, id: str) -> SandboxBundleManifest:
        """Get the manifest of the move bundle of a stopped sandbox."""
        return self._execute(_ops.export_manifest(id))

    def export_sandbox(self, id: str, *, template: bool | None = None, disk: str | None = None) -> ByteStream:
        """Return a stopped sandbox as a move bundle: a tar stream in the format sandpit-move/1.

        The bundle never has secret values. A sandbox that is not stopped
        gives a SandpitError with the code conflict. template=False leaves
        the template out of the bundle. disk is "rootfs-layer" or
        "disk-image"; the default comes from the backend. The daemon sends
        the bundle as it reads the disk, so an error in the middle breaks
        the connection, and the read of the stream fails. Do not import a
        bundle whose read failed. Close the stream at the end.
        """
        return self._open_stream(_ops.export_sandbox(id, template, disk))

    def import_sandbox(
        self,
        body: Body,
        *,
        name: str | None = None,
        workspace: str | None = None,
        backend: str | None = None,
        drop_mounts: bool = False,
        start: bool = False,
        allow_sensitive_folders: bool = False,
    ) -> Operation:
        """Send a move bundle to the daemon, and return the operation that makes the sandbox.

        Send the manifest to check_import first. An option that you do not
        set takes the value of the manifest. allow_sensitive_folders
        accepts a workspace or a mount that is the home folder of the user,
        that holds it, or that has keys or logins. The call sends no
        Idempotency-Key and does not send the bundle again, because the
        client cannot read a stream two times.
        """
        kw = _ops.import_sandbox(name, workspace, backend, drop_mounts, start, allow_sensitive_folders)
        kw["content"] = _sync_body(body)
        return self._execute(Call(kw, 202, Operation.from_dict))

    def check_import(
        self, req: SandboxImportCheck | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> SandboxImportPlan:
        """Check the manifest of a move bundle against this daemon, and return the plan of the import."""
        return self._retry(lambda key: _ops.check_import(req, key), idempotency_key)

    def create_exec(
        self, sandbox: str, req: ExecCreate | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Exec:
        """Make a command session in a sandbox.

        With agent, the call gives the agent session and starts the agent
        when it does not run: resume continues the last conversation, and
        prompt runs one task with no terminal.
        """
        return self._retry(lambda key: _ops.create_exec(sandbox, req, key), idempotency_key)

    def get_exec(self, id: str) -> Exec:
        """Get a command session."""
        return self._execute(_ops.get_exec(id))

    # Streams: the events of the daemon, attach, SSH, the display and files.

    def events(
        self,
        *,
        types: Sequence[str] | None = None,
        sandbox: str | None = None,
        last_event_id: str | None = None,
        reconnect: bool = True,
        on_reconnect: Callable[[BaseException | None], Any] | None = None,
    ) -> EventStream:
        """Return the events of the daemon as an EventStream.

        types keeps only these event types, for example ["sandbox.state"].
        sandbox keeps only the events of one sandbox. last_event_id starts
        the stream after this event: the daemon then sends the events that
        it still keeps. When the connection breaks, the stream connects
        again with a backoff (200 ms, doubled up to 5 s) and sends the ID
        of the last event, unless reconnect is False. on_reconnect, if set,
        is called before each new connection with the error of the break
        (None after a normal end). This call makes the first connection, so
        an error of the daemon raises here. The stream has no read time
        limit. Close the stream at the end.
        """

        def connect(last_id: str) -> ByteStream:
            kw = events_request(types, sandbox, last_id, False)
            kw["timeout"] = _stream_timeout(self._http.timeout)
            return self._open_stream(kw)

        return EventStream(connect, False, last_event_id, reconnect, on_reconnect)

    def ocsf_events(
        self,
        *,
        types: Sequence[str] | None = None,
        sandbox: str | None = None,
        last_event_id: str | None = None,
        reconnect: bool = True,
        on_reconnect: Callable[[BaseException | None], Any] | None = None,
    ) -> OCSFEventStream:
        """Return the events of the daemon as OCSF records (dicts). See events for the options."""

        def connect(last_id: str) -> ByteStream:
            kw = events_request(types, sandbox, last_id, True)
            kw["timeout"] = _stream_timeout(self._http.timeout)
            return self._open_stream(kw)

        return OCSFEventStream(connect, True, last_event_id, reconnect, on_reconnect)

    def attach(self, exec_id: str, *, cols: int | None = None, rows: int | None = None) -> AttachSession:
        """Attach to a command session (see create_exec), and return an AttachSession.

        With cols and rows, the client sends the terminal size first. The
        output comes from the sandbox: it is untrusted. Close the session
        at the end: the command keeps running in the sandbox.
        """
        key, headers = _ws.handshake()
        req = self._build(self._http, {**_attach_exec._get_kwargs(exec_id), "headers": headers}, None)
        session = AttachSession(_ws.connect(self._transport, req, key, MAX_FRAME + 1, self.host))
        if cols and rows and cols > 0 and rows > 0:
            try:
                session.resize(cols, rows)
            except BaseException:
                session.close()
                raise
        return session

    def dial_ssh(self, sandbox: str) -> SSHConnection:
        """Open a byte stream to the SSH server of a running sandbox.

        Run an SSH client over the stream, and check the host key against
        sandbox_ssh(sandbox).host_key. A sandbox that is not running gives
        a SandpitError with the code conflict. Close the connection at the
        end.
        """
        key, headers = _ws.handshake()
        req = self._build(self._http, {**_connect_ssh._get_kwargs(sandbox), "headers": headers}, None)
        return SSHConnection(_ws.connect(self._transport, req, key, MAX_SSH_MESSAGE, self.host))

    def dial_display(self, sandbox: str) -> DisplayConnection:
        """Open a VNC viewer connection to the display of a sandbox.

        The stream carries the bytes of one RFB connection (RFC 6143). The
        guest VNC server offers the security type None. A sandbox with no
        display gives a SandpitError with the code conflict and the reason
        display_off. A sandbox that does not run gives the code conflict. A
        sandbox with 4 open viewers gives the code too_many_requests. An
        organisation policy that does not allow the display gives the code
        forbidden and the reason org_locked. A VNC server that is not
        ready gives the code unavailable. Close the connection at the end.
        """
        key, headers = _ws.handshake()
        req = self._build(self._http, {**_connect_display._get_kwargs(sandbox), "headers": headers}, None)
        return DisplayConnection(_ws.connect(self._transport, req, key, MAX_DISPLAY_MESSAGE, self.host))

    def dial_port(self, sandbox: str, port: int) -> PortConnection:
        """Connect to a TCP port on the loopback address of a running sandbox.

        The port needs no published port. A port with no server gives a
        SandpitError with the code conflict and the reason port_closed. A
        sandbox that is not running gives the code conflict. A sandbox with
        128 open connections gives the code too_many_requests. An old guest
        agent gives the code unavailable: stop and start the sandbox. Close
        the connection at the end.
        """
        key, headers = _ws.handshake()
        req = self._build(self._http, {**_connect_port._get_kwargs(sandbox, _port(port)), "headers": headers}, None)
        return PortConnection(_ws.connect(self._transport, req, key, MAX_PORT_MESSAGE, self.host))

    def copy_from(self, sandbox: str, path: str, *, follow_links: bool = False) -> ByteStream:
        """Return a tar stream of path in a sandbox. The top entry has the base name of path.

        The stream comes from the guest, so it is untrusted, and nothing
        makes the guest keep to one top entry. Write it to the host only
        with extract_tar, and set rename to the expected top name: the base
        name of path, a new name, or "." for the contents. follow_links
        follows path when it is a symbolic link. Close the stream at the
        end.
        """
        return self._open_stream(get_files_request(sandbox, path, follow_links))

    def copy_to(self, sandbox: str, path: str, body: Body) -> None:
        """Send a tar stream to a sandbox. The guest extracts it into the folder path.

        body is bytes, a binary file or an iterable of bytes. The call
        sends no Idempotency-Key and does not send the stream again.
        """
        kw = put_files_request(sandbox, path)
        kw["content"] = _sync_body(body)
        self._execute(Call(kw, None, _no_body))

    def stat(self, sandbox: str, path: str, *, follow_links: bool = False) -> tarfile.TarInfo:
        """Return the tar header of path in a sandbox, with no file data.

        It reads only the first entry of the tar stream. A path that does
        not exist gives a SandpitError with the code not_found. The header
        comes from the guest: its name and its link target are untrusted.
        """
        with self.copy_from(sandbox, path, follow_links=follow_links) as stream:
            hdr = first_header(stream)
        if hdr is None:
            raise _stat_not_found(path)
        return hdr

    def list_ports(self, sandbox: str) -> list[Port]:
        """List the published ports of a sandbox."""
        return self._execute(_ops.list_ports(sandbox))

    def publish_port(self, sandbox: str, port: Port | Mapping[str, Any]) -> Port:
        """Publish a port of a sandbox on the host."""
        return self._execute(_ops.publish_port(sandbox, port))

    def unpublish_port(self, sandbox: str, host_port: int, *, host_ip: str | None = None) -> None:
        """Remove a published port.

        host_ip is the host address of the port, for example "127.0.0.1"
        or "::1". With no value, the call removes the port on all host
        addresses.
        """
        self._execute(_ops.unpublish_port(sandbox, host_port, host_ip))

    # Review mode. The paths, link targets and patches come from the guest.

    def sandbox_diff(
        self,
        sandbox: str,
        *,
        paths: Sequence[str] | None = None,
        stat: bool = False,
        git: bool = False,
        ignored: bool = False,
    ) -> ReviewDiff:
        """List the changes of a sandbox in review or clone mode.

        paths selects the changes at these paths, or in these folders. stat
        counts the added and the deleted lines of each text file. The list
        does not have the changes in .git folders and the changes of the
        paths that .gitignore ignores: git and ignored add them.
        """
        return self._execute(_ops.sandbox_diff(sandbox, paths, stat, git, ignored))

    def sandbox_patch(
        self,
        sandbox: str,
        *,
        paths: Sequence[str] | None = None,
        context: int | None = None,
        expect: Sequence[ReviewExpect | Mapping[str, Any]] | None = None,
        binary: bool = False,
        ignored: bool = False,
    ) -> ByteStream:
        """Return the changes of a sandbox in review or clone mode as a patch in the format of git diff.

        context is the number of context lines, from 0 to 100. expect has
        the digests of the changes that you saw, from sandbox_diff: the
        daemon then gives a conflict when the changes of the patch are not
        exactly these changes. binary puts the content of the binary files
        in the patch, and ignored adds the paths that .gitignore ignores.
        The patch comes from the guest: escape the
        control characters before you show it on a terminal. Do not use a
        patch whose read failed. Close the stream at the end.
        """
        return self._open_stream(_ops.sandbox_patch(sandbox, paths, context, expect, binary, ignored))

    def sandbox_patch_text(
        self,
        sandbox: str,
        *,
        paths: Sequence[str] | None = None,
        context: int | None = None,
        expect: Sequence[ReviewExpect | Mapping[str, Any]] | None = None,
        binary: bool = False,
        ignored: bool = False,
        max_bytes: int | None = None,
    ) -> str:
        """Read the whole patch of sandbox_patch as UTF-8 text, up to max_bytes (default 64 MiB)."""
        limit = max_bytes if max_bytes and max_bytes > 0 else DEFAULT_MAX_PATCH_BYTES
        data = bytearray()
        with self.sandbox_patch(
            sandbox, paths=paths, context=context, expect=expect, binary=binary, ignored=ignored
        ) as s:
            for chunk in s.response.iter_raw():
                data += chunk
                if len(data) > limit:
                    raise RequestError(f"the patch is larger than {limit} bytes")
        return data.decode("utf-8", "replace")

    def apply_sandbox_changes(
        self, sandbox: str, req: ReviewApply | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> ReviewApplyResult:
        """Copy the selected changes of a sandbox in review mode to the host workspace, or discard them."""
        return self._retry(lambda key: _ops.apply_sandbox_changes(sandbox, req, key), idempotency_key)

    # Checkpoints and forks. checkpoint is the ID or the name of a
    # checkpoint, or "latest".

    def list_checkpoints(self, sandbox: str) -> list[Checkpoint]:
        """List the checkpoints of a sandbox, the oldest first."""
        return self._execute(_ops.list_checkpoints(sandbox))

    def get_checkpoint(self, sandbox: str, checkpoint: str) -> Checkpoint:
        """Get one checkpoint of a sandbox."""
        return self._execute(_ops.get_checkpoint(sandbox, checkpoint))

    def create_checkpoint(
        self,
        sandbox: str,
        req: CheckpointCreate | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation that copies the state of a sandbox.

        The state is the disk, and in direct and review mode also the files
        of the workspace. A running sandbox runs on. After wait, the field
        checkpoint of the operation is the new checkpoint.
        """
        return self._retry(lambda key: _ops.create_checkpoint(sandbox, req, key), idempotency_key)

    def restore_checkpoint(
        self,
        sandbox: str,
        checkpoint: str,
        req: CheckpointRestore | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation that puts the state of a checkpoint back.

        A restore of the disk stops a running sandbox, and starts it again.
        The daemon first makes a checkpoint of the state of now: after wait,
        it is the field checkpoint of the operation.
        """
        return self._retry(lambda key: _ops.restore_checkpoint(sandbox, checkpoint, req, key), idempotency_key)

    def remove_checkpoint(self, sandbox: str, checkpoint: str) -> Checkpoint:
        """Remove a checkpoint of a sandbox, and return it."""
        return self._execute(_ops.remove_checkpoint(sandbox, checkpoint))

    def diff_checkpoint(
        self,
        sandbox: str,
        checkpoint: str,
        *,
        to: str | None = None,
        parts: Sequence[CheckpointPart | str] | None = None,
        patch: bool = False,
    ) -> CheckpointDiff:
        """List the files that changed between a checkpoint and another state.

        to is another checkpoint. With no value, it is the state of now.
        patch also gives the changes of the workspace as a patch. The paths
        and the patch come from the sandbox: escape the control characters
        before you show them on a terminal.
        """
        return self._execute(_ops.diff_checkpoint(sandbox, checkpoint, to, parts, patch))

    def fork_sandbox(
        self,
        sandbox: str,
        req: SandboxFork | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation that makes a new sandbox from the state of a sandbox.

        The source does not change, and it can run on. After wait, the field
        sandbox of the operation is the new sandbox.
        """
        return self._retry(lambda key: _ops.fork_sandbox(sandbox, req, key), idempotency_key)

    # Tasks and branches. task is the name or the ID of a task, and attempt is
    # a number from 1.

    def create_branch(
        self,
        sandbox: str,
        req: SandboxBranchCreate | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation that makes a Git branch from the work of a sandbox.

        The branch is in the host repository. After wait, the field branch of
        the operation is the result. Its branch is empty when the sandbox has
        no work.
        """
        return self._retry(lambda key: _ops.create_branch(sandbox, req, key), idempotency_key)

    def list_tasks(self) -> list[Task]:
        """List the tasks, the newest first."""
        return self._execute(_ops.list_tasks())

    def get_task(self, task: str) -> Task:
        """Get a task with its attempts."""
        return self._execute(_ops.get_task(task))

    def create_task(self, req: TaskCreate | Mapping[str, Any], *, idempotency_key: str | None = None) -> Task:
        """Run a prompt in more than one sandbox, in the background.

        There is no operation: read the task again until active is false.
        """
        return self._retry(lambda key: _ops.create_task(req, key), idempotency_key)

    def stop_task(self, task: str, *, attempt: int | None = None, idempotency_key: str | None = None) -> Task:
        """Stop all the attempts of a task that did not end, or only one attempt."""
        return self._retry(lambda key: _ops.stop_task(task, attempt, key), idempotency_key)

    def remove_task(self, task: str, *, force: bool = False) -> None:
        """Remove a task, its results and its sandboxes.

        A task with an attempt that did not end needs force.
        """
        self._execute(_ops.remove_task(task, force))

    def pick_task_attempt(
        self,
        task: str,
        attempt: int,
        req: TaskPick | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> SandboxBranch:
        """Make a Git branch of the host repository from the result of an attempt."""
        return self._retry(lambda key: _ops.pick_task_attempt(task, attempt, req, key), idempotency_key)

    def task_log(self, task: str, attempt: int, *, check: bool = False, offset: int = 0) -> ByteStream:
        """Return the output of the agent of an attempt, or of its check command.

        offset leaves out this number of bytes from the start. The output
        comes from the sandbox: escape the control characters before you show
        it on a terminal. Close the stream at the end.
        """
        return self._open_stream(_ops.task_log(task, attempt, check, offset))

    def task_diff(self, task: str, attempt: int, *, to: int | None = None) -> ByteStream:
        """Return the changes of an attempt as a patch in the format of git diff.

        With to, the patch goes from the result of the attempt to the result
        of the attempt to. The patch comes from the sandbox: escape the
        control characters before you show it on a terminal. Close the stream
        at the end.
        """
        return self._open_stream(_ops.task_diff(task, attempt, to))

    # Long operations.

    def get_operation(self, id: str) -> Operation:
        """Get a long operation."""
        return self._execute(_ops.get_operation(id))

    def cancel_operation(self, id: str) -> Operation:
        """Ask the daemon to stop a long operation."""
        return self._execute(_ops.cancel_operation(id))

    def submit_operation_code(self, id: str, code: str, *, idempotency_key: str | None = None) -> Operation:
        """Send the code of a login operation that waits for a code."""
        return self._retry(lambda key: _ops.submit_operation_code(id, code, key), idempotency_key)

    def wait(self, op_id: str, *, on_progress: Callable[[Operation], None] | None = None) -> Operation:
        """Wait until a long operation succeeds or fails, and return the final operation.

        The daemon answers each request when the operation changes. With an
        ssh:// host, and with an older daemon, wait polls the operation:
        the interval starts at 50 ms and grows to 1 s (see poll_interval).
        on_progress gets the operation each time its state or its progress
        text changes. For a failed operation, wait raises a SandpitError
        with the code and the message of the operation error, and the
        operation in its operation attribute.
        """
        poll = _OperationPoll(self._ssh, self._http.timeout.read, self._poll_min, self._poll_max)
        last: tuple[str, str] | None = None
        while True:
            op = self._execute(poll.request(op_id))
            now = (str(op.state), _progress(op))
            if on_progress is not None and now != last:
                on_progress(op)
            last = now
            if op.state == "succeeded":
                return op
            if op.state == "failed":
                raise error_from_operation(op)
            if (pause := poll.pause(op)) > 0:
                time.sleep(pause)

    # Network policy.

    def get_policy(self) -> Policy:
        """Get the policy preset and the approval settings."""
        return self._execute(_ops.get_policy())

    def update_policy(self, u: PolicyUpdate | Mapping[str, Any]) -> Policy:
        """Change the policy preset or the approval settings."""
        return self._execute(_ops.update_policy(u))

    def list_policy_rules(self, *, sandbox: str | None = None, include_preset: bool | None = None) -> list[PolicyRule]:
        """List the network rules."""
        return self._execute(_ops.list_policy_rules(sandbox, include_preset))

    def create_policy_rule(
        self, r: PolicyRuleCreate | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> PolicyRule:
        """Add a network rule."""
        return self._retry(lambda key: _ops.create_policy_rule(r, key), idempotency_key)

    def policy_groups(self) -> list[PolicyGroup]:
        """List the groups of hosts of common tools.

        A rule with the kind "group" allows the hosts of its groups.
        """
        return self._execute(_ops.policy_groups())

    def delete_policy_rules(self, *, id: str | None = None, sandbox: str | None = None) -> None:
        """Remove network rules: one rule by ID, or the rules of a sandbox."""
        self._execute(_ops.delete_policy_rules(id, sandbox))

    def check_policy(self, req: PolicyCheckRequest | Mapping[str, Any]) -> PolicyCheckResult:
        """Tell what the policy decides for a host and a port."""
        return self._execute(_ops.check_policy(req))

    def policy_log(
        self,
        *,
        sandbox: str | None = None,
        decision: str | None = None,
        since: datetime.datetime | None = None,
        limit: int | None = None,
        host: str | None = None,
        rule: str | None = None,
    ) -> list[NetworkRecord]:
        """List the network decision records, newest last.

        decision is "allow" or "deny". since must have a time zone. host is
        a host pattern as in a rule, or an IP address or range. rule is the
        ID of a rule.
        """
        return self._execute(_ops.policy_log(sandbox, decision, since, limit, host, rule))

    def policy_connections(self, *, sandbox: str | None = None) -> list[NetworkConnection]:
        """List the open connections of a sandbox, or of all sandboxes, oldest first.

        The policy log has a connection only after its end.
        """
        return self._execute(_ops.policy_connections(sandbox))

    def policy_log_ocsf(
        self,
        *,
        sandbox: str | None = None,
        decision: str | None = None,
        since: datetime.datetime | None = None,
        until: datetime.datetime | None = None,
        limit: int | None = None,
        host: str | None = None,
        rule: str | None = None,
    ) -> ByteStream:
        """Return the network decision records as OCSF records: one JSON object on each line.

        since and until must have a time zone. host and rule filter as in
        policy_log. The records have host names from the guest: escape them
        before you show them. Close the stream at the end.
        """
        return self._open_stream(_ops.policy_log_ocsf(sandbox, decision, since, until, limit, host, rule))

    # Secrets and credential services. No call returns a secret value, and
    # the value is never in an error.

    def list_secrets(self) -> list[Secret]:
        """List the secrets, with no values."""
        return self._execute(_ops.list_secrets())

    def put_secret(self, scope: str, name: str, value: str) -> Secret:
        """Set a secret.

        scope is "global", a sandbox name, or "account_NAME" for an
        account. name is a built-in service, or a custom secret with a
        definition. The daemon keeps the value in the keychain.
        """
        return self._execute(_ops.put_secret(scope, name, value, None))

    def put_custom_secret(
        self, scope: str, name: str, value: str, spec: CustomSecretSpec | Mapping[str, Any]
    ) -> Secret:
        """Set a custom secret and its definition.

        The definition names the hosts that get the value, the places of a
        request where it goes, and the guest variables that get the
        placeholder.
        """
        return self._execute(_ops.put_secret(scope, name, value, spec))

    def redefine_custom_secret(self, scope: str, name: str, spec: CustomSecretSpec | Mapping[str, Any]) -> Secret:
        """Change the definition of a custom secret and keep its value.

        A part that spec does not have stays as it is. A new host gets the
        value that the secret has.
        """
        return self._execute(_ops.redefine_custom_secret(scope, name, spec))

    def verify_secret(self, scope: str, name: str) -> SecretVerification:
        """Ask the server of a built-in service if it accepts the secret.

        The daemon sends one request that costs nothing.
        """
        return self._execute(_ops.verify_secret(scope, name))

    def delete_secret(self, scope: str, name: str) -> None:
        """Remove a secret."""
        self._execute(_ops.delete_secret(scope, name))

    def start_secret_login(
        self,
        scope: str,
        name: str,
        req: SecretLoginRequest | Mapping[str, Any],
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation of a login for a service secret."""
        return self._retry(lambda key: _ops.start_secret_login(scope, name, req, key), idempotency_key)

    def set_secret_helper(
        self, scope: str, name: str, ref: SecretHelperRef | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Secret:
        """Make a secret that a credential helper gives."""
        return self._retry(lambda key: _ops.set_secret_helper(scope, name, ref, key), idempotency_key)

    def secret_helpers(self) -> list[SecretHelper]:
        """List the credential helpers."""
        return self._execute(_ops.secret_helpers())

    def secret_helper_keys(self, name: str) -> list[SecretHelperKey]:
        """List the keys that a credential helper gives."""
        return self._execute(_ops.secret_helper_keys(name))

    def list_services(self) -> list[Service]:
        """List the credential services."""
        return self._execute(_ops.list_services())

    # Approvals.

    def list_approvals(self) -> list[Approval]:
        """List the approvals that wait for an answer."""
        return self._execute(_ops.list_approvals())

    def answer_approval(self, id: str, a: ApprovalAnswer | Mapping[str, Any]) -> Approval:
        """Answer an approval."""
        return self._execute(_ops.answer_approval(id, a))

    # Templates.

    def list_templates(self) -> list[Template]:
        """List the templates."""
        return self._execute(_ops.list_templates())

    def pull_template(self, ref: str, *, idempotency_key: str | None = None) -> Operation:
        """Start the operation that pulls a template image."""
        return self._retry(lambda key: _ops.pull_template(ref, key), idempotency_key)

    def import_template(self, body: Body, *, format: str, tag: str | None = None) -> Operation:
        """Send an image as a tar stream to the daemon, and return the operation that makes the template.

        format is "docker-archive" (the output of docker save) or
        "oci-layout" (an OCI image layout in a tar stream). tag is the
        reference of the new template. The call sends no Idempotency-Key
        and does not send the stream again.
        """
        kw = _ops.import_template(format, tag)
        kw["content"] = _sync_body(body)
        return self._execute(Call(kw, 202, Operation.from_dict))

    def save_template(self, req: TemplateSave | Mapping[str, Any], *, idempotency_key: str | None = None) -> Operation:
        """Start the operation that saves a sandbox as a template."""
        return self._retry(lambda key: _ops.save_template(req, key), idempotency_key)

    def export_template(self, id: str) -> ByteStream:
        """Return a template as a tar stream: an OCI image layout that is also a Docker archive.

        id is an ID, a digest or a reference. The daemon first looks for
        secrets in the image, and gives a SandpitError with the code conflict
        when it finds one. An error in the middle breaks the connection, and
        the read of the stream fails. Close the stream at the end.
        """
        return self._open_stream(_ops.export_template(id))

    def push_template(self, template: str, destination: str, *, idempotency_key: str | None = None) -> Operation:
        """Start the operation that copies a template to a registry.

        The daemon uses the registry logins of the host user. template is an
        ID, a digest or a reference, and destination is the reference in the
        registry. The daemon first looks for secrets in the image, as in
        export_template.
        """
        return self._retry(lambda key: _ops.push_template(template, destination, key), idempotency_key)

    def delete_template(self, id: str) -> None:
        """Remove a template."""
        self._execute(_ops.delete_template(id))

    def prune_templates(self, *, all: bool = False, dry_run: bool = False) -> TemplatePruneResult:
        """Remove the templates with no reference, and the files that a stopped pull left.

        all also removes each template that no sandbox uses. dry_run
        removes nothing, and returns what the call would remove. While a
        pull or a create runs, the call gives a SandpitError with the code
        conflict.
        """
        return self._execute(_ops.prune_templates(all, dry_run))

    # The daemon.

    def system_info(self) -> SystemInfo:
        """Get the version, the paths and the features of the daemon."""
        return self._execute(_ops.system_info())

    def health(self) -> Health:
        """Get the health of the daemon."""
        return self._execute(_ops.health())

    def disk_usage(self) -> DiskUsage:
        """Get the disk use of the daemon."""
        return self._execute(_ops.disk_usage())

    def daemon_profile(self, kind: str = "cpu", *, seconds: int | None = None) -> ByteStream:
        """Record a performance profile of the daemon, in the format of the Go tool pprof.

        kind is "cpu", "heap" or "goroutine". seconds is the time of a CPU
        profile (1 to 120, the default is 30), and the call takes that time.
        Only a client of the local socket can get a profile. The profile has
        no secrets. Close the stream at the end.
        """
        kw = _ops.daemon_profile(kind, seconds)
        kw["timeout"] = _profile_timeout(self._http.timeout, seconds)
        return self._open_stream(kw)

    def clear_mirror(self) -> int:
        """Remove the cached registry data of the mirror. Return the number of freed bytes."""
        return self._execute(_ops.clear_mirror())

    def clear_build_cache(self) -> BuildCacheClear:
        """Remove the builder sandboxes that keep the build cache and that no build uses."""
        return self._execute(_ops.clear_build_cache())

    def daemon_settings(self) -> DaemonSettings:
        """Get the settings of the daemon."""
        return self._execute(_ops.daemon_settings())

    def update_daemon_settings(self, u: DaemonSettingsUpdate | Mapping[str, Any]) -> DaemonSettings:
        """Change the settings of the daemon."""
        return self._execute(_ops.update_daemon_settings(u))

    def settings(self) -> SettingsList:
        """Get the keys of the settings file with their values.

        It needs a token with the scope admin. No value has a password or a
        token.
        """
        return self._execute(_ops.settings())

    def change_settings(self, c: SettingsChange | Mapping[str, Any]) -> SettingsChangeResult:
        """Set or remove keys of the settings file in one step.

        The daemon then reads its files again: an error of that is in reload.
        """
        return self._execute(_ops.change_settings(c))

    def set_log_level(self, level: str) -> None:
        """Change the level of the daemon log until the daemon stops.

        level is "debug", "info", "warn" or "error".
        """
        self._execute(_ops.set_log_level(level))

    def reload_daemon(self, *, idempotency_key: str | None = None) -> ReloadResult:
        """Make the daemon read the settings and the policy again.

        A part with an error keeps its old state, and does not raise an
        error: check ok and parts of the result.
        """
        return self._retry(lambda key: _ops.reload_daemon(key), idempotency_key)

    def shutdown_daemon(self, *, idempotency_key: str | None = None) -> None:
        """Ask the daemon to stop."""
        self._retry(lambda key: _ops.shutdown_daemon(key), idempotency_key)

    def remote_access(self) -> RemoteAccess:
        """Get the remote access settings of the daemon."""
        return self._execute(_ops.remote_access())

    def create_tls_client(self, req: TLSClientCreate | Mapping[str, Any]) -> TLSClientBundle:
        """Make a client bundle for a tcp:// host.

        The answer has a private key and a token: keep it in a file that
        only you can read. The call sends no Idempotency-Key, because the
        daemon would keep the answer.
        """
        return self._execute(_ops.create_tls_client(req))

    def event_sinks(self) -> list[EventSink]:
        """List the event sinks."""
        return self._execute(_ops.event_sinks())

    def put_event_sink_credential(
        self, name: str, cred: EventSinkCredential | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> None:
        """Set the credential of an event sink."""
        self._retry(lambda key: _ops.put_event_sink_credential(name, cred, key), idempotency_key)

    def driver_plugins(self) -> list[DriverPlugin]:
        """List the driver plugins."""
        return self._execute(_ops.driver_plugins())

    # Skills.

    def list_skills(self) -> list[Skill]:
        """List the skills on the host. Their texts are untrusted."""
        return self._execute(_ops.list_skills())

    def add_skill(
        self,
        body: Body,
        *,
        source: str,
        name: str | None = None,
        commit: str | None = None,
        ref: str | None = None,
        path: str | None = None,
        scope: str | None = None,
        workspace: str | None = None,
        agents: Iterable[str] | None = None,
        replace: bool = False,
    ) -> Skill:
        """Add a skill, or replace one.

        body is a tar stream with the files of the skill, with SKILL.md in
        its top folder. source is the folder or the Git URL that the skill
        comes from. The scope "user" gives the skill to each sandbox, and
        "project" to the sandboxes of workspace. The call sends no
        Idempotency-Key and does not send the stream again.
        """
        kw = _ops.add_skill(source, name, commit, ref, path, scope, workspace, agents, replace)
        kw["content"] = _sync_body(body)
        return self._execute(Call(kw, 200, Skill.from_dict))

    def remove_skill(self, name: str, *, scope: str | None = None, workspace: str | None = None) -> None:
        """Remove a skill."""
        self._execute(_ops.remove_skill(name, scope, workspace))

    # Agents.

    def list_agents(self, *, check: bool = False) -> list[AgentInfo]:
        """List the built-in agents and the agents of the user, with the version of a new sandbox.

        With check, the daemon first asks the vendors for the newest
        versions, which can take up to one minute.
        """
        return self._execute(_ops.list_agents(check))

    def update_agent(self, name: str, version: str | None = None, *, idempotency_key: str | None = None) -> Operation:
        """Start the operation that gives new sandboxes another version of an agent.

        version is "pinned", "latest" or a version number. With no version,
        the agent gets the newest version.
        """
        return self._retry(lambda key: _ops.update_agent(name, version, key), idempotency_key)

    def agent(self, name: str) -> AgentInfo:
        """Get an agent. definition is the text of the agent file of the user."""
        return self._execute(_ops.agent(name))

    def add_agent(self, req: AgentAdd | Mapping[str, Any], *, idempotency_key: str | None = None) -> AgentInfo:
        """Add an agent from the text of an agent file."""
        return self._retry(lambda key: _ops.add_agent(req, key), idempotency_key)

    def remove_agent(self, name: str) -> None:
        """Remove the agent file of an agent."""
        self._execute(_ops.remove_agent(name))

    def check_model(self, req: ModelCheck | Mapping[str, Any]) -> ModelCheckResult:
        """Check the model server of a new sandbox. With list_only, get the models of the server."""
        return self._execute(_ops.check_model(req))

    # Kits.

    def list_kits(self) -> list[Kit]:
        """List the kits in the kit store."""
        return self._execute(_ops.list_kits())

    def pull_kit(self, ref: str, *, idempotency_key: str | None = None) -> Operation:
        """Start the operation that pulls a kit."""
        return self._retry(lambda key: _ops.pull_kit(ref, key), idempotency_key)

    def inspect_kit(
        self, req: KitInspectRequest | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> KitInspection:
        """Read a kit and tell what it asks for."""
        return self._retry(lambda key: _ops.inspect_kit(req, key), idempotency_key)

    def remove_kit(self, id: str) -> None:
        """Remove a kit from the kit store."""
        self._execute(_ops.remove_kit(id))

    def list_kit_grants(self) -> list[KitGrant]:
        """List the kit grants."""
        return self._execute(_ops.list_kit_grants())

    def put_kit_grant(
        self, req: KitGrantRequest | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> KitGrant:
        """Set a kit grant."""
        return self._retry(lambda key: _ops.put_kit_grant(req, key), idempotency_key)

    def delete_kit_grant(self, id: str) -> None:
        """Remove a kit grant."""
        self._execute(_ops.delete_kit_grant(id))

    def list_host_mounts(self, *, ref: str | None = None) -> list[HostMount]:
        """List the host mounts of the kits."""
        return self._execute(_ops.list_host_mounts(ref))

    def remove_host_mount(self, id: str) -> None:
        """Remove a host mount of a kit."""
        self._execute(_ops.remove_host_mount(id))

    def list_volumes(self, *, sandbox: str | None = None, name: str | None = None) -> list[Volume]:
        """List the volumes of the kits."""
        return self._execute(_ops.list_volumes(sandbox, name))

    def remove_volume(self, name: str, *, sandbox: str | None = None) -> None:
        """Remove a volume. sandbox selects a sandbox volume."""
        self._execute(_ops.remove_volume(name, sandbox))

    def list_package_caches(self) -> list[PackageCache]:
        """List the package caches that sandboxes share."""
        return self._execute(_ops.list_package_caches())

    def remove_package_cache(self, id: str) -> None:
        """Remove a package cache and its files. No running sandbox can use it."""
        self._execute(_ops.remove_package_cache(id))

    # The conversations of the agents that the daemon keeps.

    def list_history(
        self, *, workspace: str | None = None, agent: str | None = None, sandbox: str | None = None
    ) -> list[HistoryEntry]:
        """List the conversations of the agents that the daemon keeps on its host, the last one first.

        The titles come from sandboxes: escape the control characters
        before you show them on a terminal.
        """
        return self._execute(_ops.list_history(workspace, agent, sandbox))

    def remove_history(self, id: str) -> None:
        """Remove a conversation from the host. The call does not change a sandbox."""
        self._execute(_ops.remove_history(id))

    def history_transcript(self, id: str) -> ByteStream:
        """Return a conversation as Markdown (UTF-8).

        The text comes from a sandbox, so do not trust it, and it can have
        secrets. Close the stream at the end.
        """
        return self._open_stream(_ops.history_transcript(id))

    def history_files(self, id: str) -> ByteStream:
        """Return the files of a conversation as a tar stream.

        The names are the paths in the home folder of the agent. Close the
        stream at the end.
        """
        return self._open_stream(_ops.history_files(id))

    def restore_history(self, id: str, sandbox: str) -> None:
        """Copy a conversation to a running sandbox with the same agent.

        The text can hold instructions of an attacker for the agent, so
        call it only when the user asks for it.
        """
        self._execute(_ops.restore_history(id, sandbox))

    # The tokens and the cost of the agents.

    def usage(
        self, *, since: datetime.datetime | None = None, by: str | None = None, sandbox: str | None = None
    ) -> UsageReport:
        """Return the tokens and the estimated cost of the agents.

        by is sandbox (the default), agent, model or day. The default of
        since is all days. A cost is an estimate and not an invoice.
        """
        return self._execute(_ops.usage(since, by, sandbox))

    def sandbox_budget(self, id: str) -> BudgetStatus:
        """Return the budget of a sandbox and its use."""
        return self._execute(_ops.sandbox_budget(id))

    def put_sandbox_budget(self, id: str, budget: Budget | Mapping[str, Any]) -> BudgetStatus:
        """Give a sandbox its own budget.

        A budget with no limit turns the budget of the settings off for the
        sandbox.
        """
        return self._execute(_ops.put_sandbox_budget(id, budget))

    def delete_sandbox_budget(self, id: str) -> BudgetStatus:
        """Remove the budget of a sandbox itself. The budget of the settings applies again."""
        return self._execute(_ops.delete_sandbox_budget(id))

    # The alerts of the workspace guards.

    def check_sandbox_guards(self, id: str) -> list[GuardAlert]:
        """Give the new alerts of the workspace guards for a sandbox.

        The daemon compares the files of the workspace that run programs on
        the host with the start of the session. The answer has the open
        alerts that no earlier call returned.
        """
        return self._execute(_ops.check_sandbox_guards(id))

    def list_guard_alerts(self, *, sandbox: str | None = None, closed: bool | None = None) -> list[GuardAlert]:
        """List the alerts of the workspace guards, the newest first."""
        return self._execute(_ops.list_guard_alerts(sandbox, closed))

    def guard_alert(self, id: str) -> GuardChange:
        """Get an alert with its change. The text comes from the sandbox."""
        return self._execute(_ops.guard_alert(id))

    def restore_guard_alert(self, id: str) -> GuardAlert:
        """Put the copy of an alert back.

        The copy is a Git hook or a Git config value that Sandpit removed,
        or a file as it was at the start of the session. A hook runs on the
        host, so look at the change first.
        """
        return self._execute(_ops.restore_guard_alert(id))

    def accept_guard_alert(self, id: str) -> GuardAlert:
        """Close an alert, and change no file."""
        return self._execute(_ops.accept_guard_alert(id))

    def delete_guard_alert(self, id: str) -> None:
        """Delete an alert and its copy."""
        self._execute(_ops.delete_guard_alert(id))

    # API tokens.

    def list_tokens(self) -> list[Token]:
        """List the API tokens, with no values."""
        return self._execute(_ops.list_tokens())

    def create_token(self, req: TokenCreate | Mapping[str, Any]) -> TokenCreated:
        """Make an API token.

        The answer has the value of the token, one time only. The call
        sends no Idempotency-Key, because the daemon would keep the answer.
        """
        return self._execute(_ops.create_token(req))

    def delete_token(self, id: str) -> None:
        """Remove an API token."""
        self._execute(_ops.delete_token(id))

    # MCP servers.

    def list_mcp_servers(self, *, scope: str | None = None, sandbox: str | None = None) -> list[McpServer]:
        """List the MCP servers."""
        return self._execute(_ops.list_mcp_servers(scope, sandbox))

    def mcp_server(self, scope: str, name: str) -> McpServer:
        """Get an MCP server."""
        return self._execute(_ops.mcp_server(scope, name))

    def put_mcp_server(
        self, scope: str, name: str, spec: McpServerSpec | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> McpServer:
        """Add or change an MCP server."""
        return self._retry(lambda key: _ops.put_mcp_server(scope, name, spec, key), idempotency_key)

    def delete_mcp_server(self, scope: str, name: str) -> None:
        """Remove an MCP server."""
        self._execute(_ops.delete_mcp_server(scope, name))

    def approve_mcp_server(self, scope: str, name: str, *, idempotency_key: str | None = None) -> McpServer:
        """Approve an MCP server."""
        return self._retry(lambda key: _ops.approve_mcp_server(scope, name, key), idempotency_key)

    def start_mcp_login(
        self,
        scope: str,
        name: str,
        req: McpLoginRequest | Mapping[str, Any],
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation of a login for an MCP server."""
        return self._retry(lambda key: _ops.start_mcp_login(scope, name, req, key), idempotency_key)

    def delete_mcp_login(self, scope: str, name: str) -> None:
        """Remove the login of an MCP server."""
        self._execute(_ops.delete_mcp_login(scope, name))

    # The organisation policy.

    def org_policy(self) -> OrgPolicy:
        """Get the organisation policy."""
        return self._execute(_ops.org_policy())

    def reload_org_policy(self, *, idempotency_key: str | None = None) -> OrgPolicy:
        """Read the organisation policy file again."""
        return self._retry(lambda key: _ops.reload_org_policy(key), idempotency_key)


class AsyncClient(_Common):
    """The async form of Client, for asyncio or trio (through AnyIO).

    The options and the helpers are the options and the helpers of
    Client. Each helper is a coroutine. Call aclose at the end, or use the
    client in an async with statement.
    """

    def __init__(
        self,
        host: str | None = None,
        *,
        token: str | None = None,
        tls_bundle: str | os.PathLike[str] | None = None,
        tls: TLSOptions | None = None,
        user_agent: str | None = None,
        timeout: float | None = None,
        max_response_bytes: int | None = None,
        poll_interval: tuple[float, float] | None = None,
        paths: PathEnv | None = None,
        ssh_command: str | None = None,
    ) -> None:
        s = _setup(
            host, token, tls_bundle, tls, user_agent, timeout, max_response_bytes, poll_interval, paths, ssh_command
        )
        self._init_common(s)
        transport = AsyncDaemonTransport(
            s.daemon,
            tls=s.tls,
            token=s.token,
            uid=s.uid,
            max_response_bytes=s.max_response_bytes,
            servername=s.servername,
            ssh_command=s.ssh_command,
        )
        self._transport = transport
        self._http = httpx2.AsyncClient(
            base_url=self.base_url,
            transport=transport,
            headers=s.headers,
            timeout=s.timeout,
            follow_redirects=False,
            trust_env=False,
        )
        self.raw = RawClient(base_url=self.base_url).set_async_httpx_client(self._http)
        """The generated client (see Client.raw). Use its asyncio functions."""

    @classmethod
    def from_env(cls, env: Mapping[str, str] | None = None, **kwargs: Any) -> Self:
        """Return a client for the host in SANDPIT_HOST. See Client.from_env."""
        return cls(**_env_options(os.environ if env is None else env, kwargs))

    async def aclose(self) -> None:
        """Close the connections to the daemon. You can call aclose more than one time."""
        await self._http.aclose()

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(
        self, exc_type: type[BaseException] | None, exc: BaseException | None, tb: TracebackType | None
    ) -> None:
        await self.aclose()

    @property
    def http(self) -> httpx2.AsyncClient:
        """The httpx2 client that sends the requests to the daemon."""
        return self._http

    async def request(
        self,
        method: str,
        path: str,
        *,
        max_response_bytes: int | None = DEFAULT_MAX_RESPONSE_BYTES,
        **kwargs: Any,
    ) -> httpx2.Response:
        """Send a request to the daemon and return the answer. See Client.request."""
        _check_path(path)
        req = self._build(self._http, {"method": method, "url": path, **kwargs}, max_response_bytes)
        return await self._http.send(req)

    async def stream(self, method: str, path: str, **kwargs: Any) -> AsyncByteStream:
        """Send a request to the daemon and return the answer as a stream. See Client.stream."""
        _check_path(path)
        req = self._build(self._http, {"method": method, "url": path, **kwargs}, None)
        return AsyncByteStream(await self._http.send(req, stream=True))

    async def _execute(self, call: Call[T]) -> T:
        resp = await self._http.send(self._build(self._http, call.kwargs, self._max))
        return _finish(call, resp.status_code, resp.content)

    async def _retry(self, build: Callable[[str], Call[T]], key: str | None) -> T:
        k = key or _key()
        attempt = 0
        while True:
            try:
                return await self._execute(build(k))
            except RequestError as err:
                if attempt + 1 >= _MAX_ATTEMPTS or not err.retryable:
                    raise
            attempt += 1
            await anyio.sleep(attempt * 0.1)

    async def _open_stream(self, kwargs: dict[str, Any]) -> AsyncByteStream:
        resp = await self._http.send(self._build(self._http, kwargs, None), stream=True)
        if resp.status_code != 200:
            try:
                data = bytearray()
                async for chunk in resp.aiter_raw():
                    data += chunk
                    if len(data) >= MAX_ERROR_BODY:
                        break
            finally:
                await resp.aclose()
            raise error_from_body(resp.status_code, bytes(data[:MAX_ERROR_BODY]))
        return AsyncByteStream(resp)

    # Sandboxes and command sessions.

    async def list_sandboxes(
        self,
        *,
        workspace: str | None = None,
        agent: str | None = None,
        label: Sequence[str] | None = None,
        usage: bool | None = None,
        helpers: bool | None = None,
    ) -> list[Sandbox]:
        """List the sandboxes. See Client.list_sandboxes."""
        return await self._execute(_ops.list_sandboxes(workspace, agent, label, usage, helpers))

    async def get_sandbox(self, id: str) -> Sandbox:
        """Get one sandbox by ID or name."""
        return await self._execute(_ops.get_sandbox(id))

    async def create_sandbox(
        self, req: SandboxCreate | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that creates a sandbox. See Client.create_sandbox."""
        return await self._retry(lambda key: _ops.create_sandbox(req, key), idempotency_key)

    async def start_sandbox(
        self, id: str, *, start_agent: bool | None = None, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that starts a stopped sandbox.

        With start_agent=False, the sandbox starts with no agent session.
        create_exec with agent then starts the agent, for example with
        resume or agent_args. A daemon with no agent-run in the features of
        system_info starts the agent too.
        """
        return await self._retry(lambda key: _ops.start_sandbox(id, start_agent, key), idempotency_key)

    async def stop_sandbox(
        self, id: str, *, timeout: int | None = None, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that stops a sandbox. See Client.stop_sandbox."""
        return await self._retry(lambda key: _ops.stop_sandbox(id, timeout, key), idempotency_key)

    async def restart_sandbox(
        self, id: str, *, timeout: int | None = None, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that stops a sandbox and starts it again. See Client.restart_sandbox."""
        return await self._retry(lambda key: _ops.restart_sandbox(id, timeout, key), idempotency_key)

    async def update_sandbox(self, id: str, req: SandboxUpdate | Mapping[str, Any]) -> Sandbox:
        """Change the settings of a sandbox, and return the sandbox. See Client.update_sandbox."""
        return await self._execute(_ops.update_sandbox(id, req))

    @opening
    async def sandbox_logs(
        self, id: str, *, source: str | None = None, tail: int | None = None, follow: bool = False
    ) -> AsyncLogStream:
        """Return the logs of a sandbox as an AsyncLogStream. See Client.sandbox_logs."""
        kw = _ops.sandbox_logs(id, source, tail, follow)
        if follow:
            kw["timeout"] = _stream_timeout(self._http.timeout)
        return AsyncLogStream((await self._open_stream(kw)).response)

    async def remove_sandbox(self, id: str, *, force: bool = False, worktree: bool = False) -> Operation:
        """Start the operation that removes a sandbox and its disk. See Client.remove_sandbox."""
        return await self._execute(_ops.remove_sandbox(id, force, worktree))

    async def check_sandbox_clone(self, id: str) -> Sandbox:
        """Count the commits and the files that only the clone of a sandbox has. See Client.check_sandbox_clone."""
        return await self._execute(_ops.check_sandbox_clone(id))

    async def recreate_sandbox(
        self, id: str, req: SandboxRecreate | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that makes a sandbox again from its template and its kits."""
        return await self._retry(lambda key: _ops.recreate_sandbox(id, req, key), idempotency_key)

    async def renew_lease(self, id: str, lease_id: str) -> None:
        """Start the lease time of a builder sandbox again. See Client.renew_lease."""
        await self._execute(_ops.renew_lease(id, lease_id))

    async def release_builder(self, id: str, lease_id: str, *, keep: bool = False) -> Operation:
        """End the lease of a builder sandbox. See Client.release_builder."""
        return await self._execute(_ops.release_builder(id, lease_id, keep))

    async def sandbox_kit(self, id: str) -> SandboxKit:
        """Get the kits of a sandbox and their state."""
        return await self._execute(_ops.sandbox_kit(id))

    async def sandbox_mcp(self, id: str, *, tools: bool | None = None) -> SandboxMcp:
        """Get the MCP servers of a sandbox."""
        return await self._execute(_ops.sandbox_mcp(id, tools))

    async def sandbox_ssh(self, id: str) -> SSHEndpoint:
        """Get the SSH endpoint of a sandbox."""
        return await self._execute(_ops.sandbox_ssh(id))

    async def sandbox_display(self, id: str) -> SandboxDisplay:
        """Get the display of a sandbox. See Client.sandbox_display."""
        return await self._execute(_ops.sandbox_display(id))

    async def export_manifest(self, id: str) -> SandboxBundleManifest:
        """Get the manifest of the move bundle of a stopped sandbox."""
        return await self._execute(_ops.export_manifest(id))

    @opening
    async def export_sandbox(
        self, id: str, *, template: bool | None = None, disk: str | None = None
    ) -> AsyncByteStream:
        """Return a stopped sandbox as a move bundle. See Client.export_sandbox."""
        return await self._open_stream(_ops.export_sandbox(id, template, disk))

    async def import_sandbox(
        self,
        body: AsyncBody,
        *,
        name: str | None = None,
        workspace: str | None = None,
        backend: str | None = None,
        drop_mounts: bool = False,
        start: bool = False,
        allow_sensitive_folders: bool = False,
    ) -> Operation:
        """Send a move bundle to the daemon. See Client.import_sandbox."""
        kw = _ops.import_sandbox(name, workspace, backend, drop_mounts, start, allow_sensitive_folders)
        kw["content"] = _async_body(body)
        return await self._execute(Call(kw, 202, Operation.from_dict))

    async def check_import(
        self, req: SandboxImportCheck | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> SandboxImportPlan:
        """Check the manifest of a move bundle against this daemon."""
        return await self._retry(lambda key: _ops.check_import(req, key), idempotency_key)

    async def create_exec(
        self, sandbox: str, req: ExecCreate | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Exec:
        """Make a command session in a sandbox.

        With agent, the call gives the agent session and starts the agent
        when it does not run: resume continues the last conversation, and
        prompt runs one task with no terminal.
        """
        return await self._retry(lambda key: _ops.create_exec(sandbox, req, key), idempotency_key)

    async def get_exec(self, id: str) -> Exec:
        """Get a command session."""
        return await self._execute(_ops.get_exec(id))

    # Streams: the events of the daemon, attach, SSH, the display and files.

    @opening
    async def events(
        self,
        *,
        types: Sequence[str] | None = None,
        sandbox: str | None = None,
        last_event_id: str | None = None,
        reconnect: bool = True,
        on_reconnect: Callable[[BaseException | None], Any] | None = None,
    ) -> AsyncEventStream:
        """Return the events of the daemon as an AsyncEventStream. See Client.events."""

        async def connect(last_id: str) -> AsyncByteStream:
            kw = events_request(types, sandbox, last_id, False)
            kw["timeout"] = _stream_timeout(self._http.timeout)
            return await self._open_stream(kw)

        stream = AsyncEventStream(connect, False, last_event_id, reconnect, on_reconnect)
        await stream._connect()
        return stream

    @opening
    async def ocsf_events(
        self,
        *,
        types: Sequence[str] | None = None,
        sandbox: str | None = None,
        last_event_id: str | None = None,
        reconnect: bool = True,
        on_reconnect: Callable[[BaseException | None], Any] | None = None,
    ) -> AsyncOCSFEventStream:
        """Return the events of the daemon as OCSF records. See Client.ocsf_events."""

        async def connect(last_id: str) -> AsyncByteStream:
            kw = events_request(types, sandbox, last_id, True)
            kw["timeout"] = _stream_timeout(self._http.timeout)
            return await self._open_stream(kw)

        stream = AsyncOCSFEventStream(connect, True, last_event_id, reconnect, on_reconnect)
        await stream._connect()
        return stream

    @opening
    async def attach(self, exec_id: str, *, cols: int | None = None, rows: int | None = None) -> AsyncAttachSession:
        """Attach to a command session, and return an AsyncAttachSession. See Client.attach."""
        key, headers = _ws.handshake()
        req = self._build(self._http, {**_attach_exec._get_kwargs(exec_id), "headers": headers}, None)
        session = AsyncAttachSession(await _ws.connect_async(self._transport, req, key, MAX_FRAME + 1, self.host))
        if cols and rows and cols > 0 and rows > 0:
            try:
                await session.resize(cols, rows)
            except BaseException:
                with anyio.CancelScope(shield=True):
                    await session.aclose()
                raise
        return session

    @opening
    async def dial_ssh(self, sandbox: str) -> AsyncSSHConnection:
        """Open a byte stream to the SSH server of a running sandbox. See Client.dial_ssh."""
        key, headers = _ws.handshake()
        req = self._build(self._http, {**_connect_ssh._get_kwargs(sandbox), "headers": headers}, None)
        return AsyncSSHConnection(await _ws.connect_async(self._transport, req, key, MAX_SSH_MESSAGE, self.host))

    @opening
    async def dial_display(self, sandbox: str) -> AsyncDisplayConnection:
        """Open a VNC viewer connection to the display of a sandbox. See Client.dial_display."""
        key, headers = _ws.handshake()
        req = self._build(self._http, {**_connect_display._get_kwargs(sandbox), "headers": headers}, None)
        return AsyncDisplayConnection(
            await _ws.connect_async(self._transport, req, key, MAX_DISPLAY_MESSAGE, self.host)
        )

    @opening
    async def dial_port(self, sandbox: str, port: int) -> AsyncPortConnection:
        """Connect to a TCP port on the loopback address of a running sandbox. See Client.dial_port."""
        key, headers = _ws.handshake()
        req = self._build(self._http, {**_connect_port._get_kwargs(sandbox, _port(port)), "headers": headers}, None)
        return AsyncPortConnection(await _ws.connect_async(self._transport, req, key, MAX_PORT_MESSAGE, self.host))

    @opening
    async def copy_from(self, sandbox: str, path: str, *, follow_links: bool = False) -> AsyncByteStream:
        """Return a tar stream of path in a sandbox. See Client.copy_from.

        Write it to the host only with extract_tar_async.
        """
        return await self._open_stream(get_files_request(sandbox, path, follow_links))

    async def copy_to(self, sandbox: str, path: str, body: AsyncBody) -> None:
        """Send a tar stream to a sandbox. See Client.copy_to.

        body can also be an async iterable of bytes.
        """
        kw = put_files_request(sandbox, path)
        kw["content"] = _async_body(body)
        await self._execute(Call(kw, None, _no_body))

    async def stat(self, sandbox: str, path: str, *, follow_links: bool = False) -> tarfile.TarInfo:
        """Return the tar header of path in a sandbox. See Client.stat."""
        stream = await self.copy_from(sandbox, path, follow_links=follow_links)
        try:
            hdr = await first_header_async(stream)
        finally:
            with anyio.CancelScope(shield=True):
                await stream.aclose()
        if hdr is None:
            raise _stat_not_found(path)
        return hdr

    async def list_ports(self, sandbox: str) -> list[Port]:
        """List the published ports of a sandbox."""
        return await self._execute(_ops.list_ports(sandbox))

    async def publish_port(self, sandbox: str, port: Port | Mapping[str, Any]) -> Port:
        """Publish a port of a sandbox on the host."""
        return await self._execute(_ops.publish_port(sandbox, port))

    async def unpublish_port(self, sandbox: str, host_port: int, *, host_ip: str | None = None) -> None:
        """Remove a published port. See Client.unpublish_port."""
        await self._execute(_ops.unpublish_port(sandbox, host_port, host_ip))

    async def sandbox_diff(
        self,
        sandbox: str,
        *,
        paths: Sequence[str] | None = None,
        stat: bool = False,
        git: bool = False,
        ignored: bool = False,
    ) -> ReviewDiff:
        """List the changes of a sandbox in review or clone mode."""
        return await self._execute(_ops.sandbox_diff(sandbox, paths, stat, git, ignored))

    @opening
    async def sandbox_patch(
        self,
        sandbox: str,
        *,
        paths: Sequence[str] | None = None,
        context: int | None = None,
        expect: Sequence[ReviewExpect | Mapping[str, Any]] | None = None,
        binary: bool = False,
        ignored: bool = False,
    ) -> AsyncByteStream:
        """Return the changes of a sandbox in review or clone mode as a patch. See Client.sandbox_patch."""
        return await self._open_stream(_ops.sandbox_patch(sandbox, paths, context, expect, binary, ignored))

    async def sandbox_patch_text(
        self,
        sandbox: str,
        *,
        paths: Sequence[str] | None = None,
        context: int | None = None,
        expect: Sequence[ReviewExpect | Mapping[str, Any]] | None = None,
        binary: bool = False,
        ignored: bool = False,
        max_bytes: int | None = None,
    ) -> str:
        """Read the whole patch as UTF-8 text, up to max_bytes (default 64 MiB)."""
        limit = max_bytes if max_bytes and max_bytes > 0 else DEFAULT_MAX_PATCH_BYTES
        data = bytearray()
        async with await self.sandbox_patch(
            sandbox, paths=paths, context=context, expect=expect, binary=binary, ignored=ignored
        ) as s:
            async for chunk in s.response.aiter_raw():
                data += chunk
                if len(data) > limit:
                    raise RequestError(f"the patch is larger than {limit} bytes")
        return data.decode("utf-8", "replace")

    async def apply_sandbox_changes(
        self, sandbox: str, req: ReviewApply | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> ReviewApplyResult:
        """Copy the selected changes of a sandbox in review mode to the host workspace, or discard them."""
        return await self._retry(lambda key: _ops.apply_sandbox_changes(sandbox, req, key), idempotency_key)

    # Checkpoints and forks. checkpoint is the ID or the name of a
    # checkpoint, or "latest".

    async def list_checkpoints(self, sandbox: str) -> list[Checkpoint]:
        """List the checkpoints of a sandbox, the oldest first."""
        return await self._execute(_ops.list_checkpoints(sandbox))

    async def get_checkpoint(self, sandbox: str, checkpoint: str) -> Checkpoint:
        """Get one checkpoint of a sandbox."""
        return await self._execute(_ops.get_checkpoint(sandbox, checkpoint))

    async def create_checkpoint(
        self,
        sandbox: str,
        req: CheckpointCreate | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation that copies the state of a sandbox.

        The state is the disk, and in direct and review mode also the files
        of the workspace. A running sandbox runs on. After wait, the field
        checkpoint of the operation is the new checkpoint.
        """
        return await self._retry(lambda key: _ops.create_checkpoint(sandbox, req, key), idempotency_key)

    async def restore_checkpoint(
        self,
        sandbox: str,
        checkpoint: str,
        req: CheckpointRestore | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation that puts the state of a checkpoint back.

        A restore of the disk stops a running sandbox, and starts it again.
        The daemon first makes a checkpoint of the state of now: after wait,
        it is the field checkpoint of the operation.
        """
        return await self._retry(lambda key: _ops.restore_checkpoint(sandbox, checkpoint, req, key), idempotency_key)

    async def remove_checkpoint(self, sandbox: str, checkpoint: str) -> Checkpoint:
        """Remove a checkpoint of a sandbox, and return it."""
        return await self._execute(_ops.remove_checkpoint(sandbox, checkpoint))

    async def diff_checkpoint(
        self,
        sandbox: str,
        checkpoint: str,
        *,
        to: str | None = None,
        parts: Sequence[CheckpointPart | str] | None = None,
        patch: bool = False,
    ) -> CheckpointDiff:
        """List the files that changed between a checkpoint and another state.

        to is another checkpoint. With no value, it is the state of now.
        patch also gives the changes of the workspace as a patch. The paths
        and the patch come from the sandbox: escape the control characters
        before you show them on a terminal.
        """
        return await self._execute(_ops.diff_checkpoint(sandbox, checkpoint, to, parts, patch))

    async def fork_sandbox(
        self,
        sandbox: str,
        req: SandboxFork | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation that makes a new sandbox from the state of a sandbox.

        The source does not change, and it can run on. After wait, the field
        sandbox of the operation is the new sandbox.
        """
        return await self._retry(lambda key: _ops.fork_sandbox(sandbox, req, key), idempotency_key)

    # Tasks and branches. task is the name or the ID of a task, and attempt is
    # a number from 1.

    async def create_branch(
        self,
        sandbox: str,
        req: SandboxBranchCreate | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation that makes a Git branch from the work of a sandbox.

        The branch is in the host repository. After wait, the field branch of
        the operation is the result. Its branch is empty when the sandbox has
        no work.
        """
        return await self._retry(lambda key: _ops.create_branch(sandbox, req, key), idempotency_key)

    async def list_tasks(self) -> list[Task]:
        """List the tasks, the newest first."""
        return await self._execute(_ops.list_tasks())

    async def get_task(self, task: str) -> Task:
        """Get a task with its attempts."""
        return await self._execute(_ops.get_task(task))

    async def create_task(self, req: TaskCreate | Mapping[str, Any], *, idempotency_key: str | None = None) -> Task:
        """Run a prompt in more than one sandbox, in the background.

        There is no operation: read the task again until active is false.
        """
        return await self._retry(lambda key: _ops.create_task(req, key), idempotency_key)

    async def stop_task(self, task: str, *, attempt: int | None = None, idempotency_key: str | None = None) -> Task:
        """Stop all the attempts of a task that did not end, or only one attempt."""
        return await self._retry(lambda key: _ops.stop_task(task, attempt, key), idempotency_key)

    async def remove_task(self, task: str, *, force: bool = False) -> None:
        """Remove a task, its results and its sandboxes.

        A task with an attempt that did not end needs force.
        """
        await self._execute(_ops.remove_task(task, force))

    async def pick_task_attempt(
        self,
        task: str,
        attempt: int,
        req: TaskPick | Mapping[str, Any] | None = None,
        *,
        idempotency_key: str | None = None,
    ) -> SandboxBranch:
        """Make a Git branch of the host repository from the result of an attempt."""
        return await self._retry(lambda key: _ops.pick_task_attempt(task, attempt, req, key), idempotency_key)

    async def task_log(self, task: str, attempt: int, *, check: bool = False, offset: int = 0) -> AsyncByteStream:
        """Return the output of the agent of an attempt, or of its check command.

        offset leaves out this number of bytes from the start. The output
        comes from the sandbox: escape the control characters before you show
        it on a terminal. Close the stream at the end.
        """
        return await self._open_stream(_ops.task_log(task, attempt, check, offset))

    async def task_diff(self, task: str, attempt: int, *, to: int | None = None) -> AsyncByteStream:
        """Return the changes of an attempt as a patch in the format of git diff.

        With to, the patch goes from the result of the attempt to the result
        of the attempt to. The patch comes from the sandbox: escape the
        control characters before you show it on a terminal. Close the stream
        at the end.
        """
        return await self._open_stream(_ops.task_diff(task, attempt, to))

    async def get_operation(self, id: str) -> Operation:
        """Get a long operation."""
        return await self._execute(_ops.get_operation(id))

    async def cancel_operation(self, id: str) -> Operation:
        """Ask the daemon to stop a long operation."""
        return await self._execute(_ops.cancel_operation(id))

    async def submit_operation_code(self, id: str, code: str, *, idempotency_key: str | None = None) -> Operation:
        """Send the code of a login operation that waits for a code."""
        return await self._retry(lambda key: _ops.submit_operation_code(id, code, key), idempotency_key)

    async def wait(
        self,
        op_id: str,
        *,
        on_progress: Callable[[Operation], None] | Callable[[Operation], Awaitable[None]] | None = None,
    ) -> Operation:
        """Wait until a long operation succeeds or fails. See Client.wait.

        on_progress can be a function or a coroutine function.
        """
        poll = _OperationPoll(self._ssh, self._http.timeout.read, self._poll_min, self._poll_max)
        last: tuple[str, str] | None = None
        while True:
            op = await self._execute(poll.request(op_id))
            now = (str(op.state), _progress(op))
            if on_progress is not None and now != last:
                result = on_progress(op)
                if isinstance(result, Awaitable):
                    await result
            last = now
            if op.state == "succeeded":
                return op
            if op.state == "failed":
                raise error_from_operation(op)
            if (pause := poll.pause(op)) > 0:
                await anyio.sleep(pause)

    async def get_policy(self) -> Policy:
        """Get the policy preset and the approval settings."""
        return await self._execute(_ops.get_policy())

    async def update_policy(self, u: PolicyUpdate | Mapping[str, Any]) -> Policy:
        """Change the policy preset or the approval settings."""
        return await self._execute(_ops.update_policy(u))

    async def list_policy_rules(
        self, *, sandbox: str | None = None, include_preset: bool | None = None
    ) -> list[PolicyRule]:
        """List the network rules."""
        return await self._execute(_ops.list_policy_rules(sandbox, include_preset))

    async def create_policy_rule(
        self, r: PolicyRuleCreate | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> PolicyRule:
        """Add a network rule."""
        return await self._retry(lambda key: _ops.create_policy_rule(r, key), idempotency_key)

    async def policy_groups(self) -> list[PolicyGroup]:
        """List the groups of hosts of common tools. See Client.policy_groups."""
        return await self._execute(_ops.policy_groups())

    async def delete_policy_rules(self, *, id: str | None = None, sandbox: str | None = None) -> None:
        """Remove network rules: one rule by ID, or the rules of a sandbox."""
        await self._execute(_ops.delete_policy_rules(id, sandbox))

    async def check_policy(self, req: PolicyCheckRequest | Mapping[str, Any]) -> PolicyCheckResult:
        """Tell what the policy decides for a host and a port."""
        return await self._execute(_ops.check_policy(req))

    async def policy_log(
        self,
        *,
        sandbox: str | None = None,
        decision: str | None = None,
        since: datetime.datetime | None = None,
        limit: int | None = None,
        host: str | None = None,
        rule: str | None = None,
    ) -> list[NetworkRecord]:
        """List the network decision records, newest last. See Client.policy_log."""
        return await self._execute(_ops.policy_log(sandbox, decision, since, limit, host, rule))

    async def policy_connections(self, *, sandbox: str | None = None) -> list[NetworkConnection]:
        """List the open connections, oldest first. See Client.policy_connections."""
        return await self._execute(_ops.policy_connections(sandbox))

    @opening
    async def policy_log_ocsf(
        self,
        *,
        sandbox: str | None = None,
        decision: str | None = None,
        since: datetime.datetime | None = None,
        until: datetime.datetime | None = None,
        limit: int | None = None,
        host: str | None = None,
        rule: str | None = None,
    ) -> AsyncByteStream:
        """Return the network decision records as OCSF records. See Client.policy_log_ocsf."""
        return await self._open_stream(_ops.policy_log_ocsf(sandbox, decision, since, until, limit, host, rule))

    async def list_secrets(self) -> list[Secret]:
        """List the secrets, with no values."""
        return await self._execute(_ops.list_secrets())

    async def put_secret(self, scope: str, name: str, value: str) -> Secret:
        """Set a secret. See Client.put_secret."""
        return await self._execute(_ops.put_secret(scope, name, value, None))

    async def put_custom_secret(
        self, scope: str, name: str, value: str, spec: CustomSecretSpec | Mapping[str, Any]
    ) -> Secret:
        """Set a custom secret and its definition."""
        return await self._execute(_ops.put_secret(scope, name, value, spec))

    async def redefine_custom_secret(self, scope: str, name: str, spec: CustomSecretSpec | Mapping[str, Any]) -> Secret:
        """Change a custom secret and keep its value. See Client.redefine_custom_secret."""
        return await self._execute(_ops.redefine_custom_secret(scope, name, spec))

    async def verify_secret(self, scope: str, name: str) -> SecretVerification:
        """Ask the server of a service if it accepts the secret. See Client.verify_secret."""
        return await self._execute(_ops.verify_secret(scope, name))

    async def delete_secret(self, scope: str, name: str) -> None:
        """Remove a secret."""
        await self._execute(_ops.delete_secret(scope, name))

    async def start_secret_login(
        self,
        scope: str,
        name: str,
        req: SecretLoginRequest | Mapping[str, Any],
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation of a login for a service secret."""
        return await self._retry(lambda key: _ops.start_secret_login(scope, name, req, key), idempotency_key)

    async def set_secret_helper(
        self, scope: str, name: str, ref: SecretHelperRef | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Secret:
        """Make a secret that a credential helper gives."""
        return await self._retry(lambda key: _ops.set_secret_helper(scope, name, ref, key), idempotency_key)

    async def secret_helpers(self) -> list[SecretHelper]:
        """List the credential helpers."""
        return await self._execute(_ops.secret_helpers())

    async def secret_helper_keys(self, name: str) -> list[SecretHelperKey]:
        """List the keys that a credential helper gives."""
        return await self._execute(_ops.secret_helper_keys(name))

    async def list_services(self) -> list[Service]:
        """List the credential services."""
        return await self._execute(_ops.list_services())

    async def list_approvals(self) -> list[Approval]:
        """List the approvals that wait for an answer."""
        return await self._execute(_ops.list_approvals())

    async def answer_approval(self, id: str, a: ApprovalAnswer | Mapping[str, Any]) -> Approval:
        """Answer an approval."""
        return await self._execute(_ops.answer_approval(id, a))

    async def list_templates(self) -> list[Template]:
        """List the templates."""
        return await self._execute(_ops.list_templates())

    async def pull_template(self, ref: str, *, idempotency_key: str | None = None) -> Operation:
        """Start the operation that pulls a template image."""
        return await self._retry(lambda key: _ops.pull_template(ref, key), idempotency_key)

    async def import_template(self, body: AsyncBody, *, format: str, tag: str | None = None) -> Operation:
        """Send an image as a tar stream to the daemon. See Client.import_template."""
        kw = _ops.import_template(format, tag)
        kw["content"] = _async_body(body)
        return await self._execute(Call(kw, 202, Operation.from_dict))

    async def save_template(
        self, req: TemplateSave | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that saves a sandbox as a template."""
        return await self._retry(lambda key: _ops.save_template(req, key), idempotency_key)

    async def export_template(self, id: str) -> AsyncByteStream:
        """Return a template as a tar stream. See Client.export_template."""
        return await self._open_stream(_ops.export_template(id))

    async def push_template(self, template: str, destination: str, *, idempotency_key: str | None = None) -> Operation:
        """Start the operation that copies a template to a registry. See Client.push_template."""
        return await self._retry(lambda key: _ops.push_template(template, destination, key), idempotency_key)

    async def delete_template(self, id: str) -> None:
        """Remove a template."""
        await self._execute(_ops.delete_template(id))

    async def prune_templates(self, *, all: bool = False, dry_run: bool = False) -> TemplatePruneResult:
        """Remove the templates and files that nothing uses. See Client.prune_templates."""
        return await self._execute(_ops.prune_templates(all, dry_run))

    async def system_info(self) -> SystemInfo:
        """Get the version, the paths and the features of the daemon."""
        return await self._execute(_ops.system_info())

    async def health(self) -> Health:
        """Get the health of the daemon."""
        return await self._execute(_ops.health())

    async def disk_usage(self) -> DiskUsage:
        """Get the disk use of the daemon."""
        return await self._execute(_ops.disk_usage())

    async def daemon_profile(self, kind: str = "cpu", *, seconds: int | None = None) -> AsyncByteStream:
        """Record a performance profile of the daemon. See Client.daemon_profile."""
        kw = _ops.daemon_profile(kind, seconds)
        kw["timeout"] = _profile_timeout(self._http.timeout, seconds)
        return await self._open_stream(kw)

    async def clear_mirror(self) -> int:
        """Remove the cached registry data of the mirror. Return the number of freed bytes."""
        return await self._execute(_ops.clear_mirror())

    async def clear_build_cache(self) -> BuildCacheClear:
        """Remove the builder sandboxes that keep the build cache and that no build uses."""
        return await self._execute(_ops.clear_build_cache())

    async def daemon_settings(self) -> DaemonSettings:
        """Get the settings of the daemon."""
        return await self._execute(_ops.daemon_settings())

    async def update_daemon_settings(self, u: DaemonSettingsUpdate | Mapping[str, Any]) -> DaemonSettings:
        """Change the settings of the daemon."""
        return await self._execute(_ops.update_daemon_settings(u))

    async def settings(self) -> SettingsList:
        """Get the keys of the settings file with their values. See Client.settings."""
        return await self._execute(_ops.settings())

    async def change_settings(self, c: SettingsChange | Mapping[str, Any]) -> SettingsChangeResult:
        """Set or remove keys of the settings file in one step. See Client.change_settings."""
        return await self._execute(_ops.change_settings(c))

    async def set_log_level(self, level: str) -> None:
        """Change the level of the daemon log until the daemon stops. See Client.set_log_level."""
        await self._execute(_ops.set_log_level(level))

    async def reload_daemon(self, *, idempotency_key: str | None = None) -> ReloadResult:
        """Make the daemon read the settings and the policy again. See Client.reload_daemon."""
        return await self._retry(lambda key: _ops.reload_daemon(key), idempotency_key)

    async def shutdown_daemon(self, *, idempotency_key: str | None = None) -> None:
        """Ask the daemon to stop."""
        await self._retry(lambda key: _ops.shutdown_daemon(key), idempotency_key)

    async def remote_access(self) -> RemoteAccess:
        """Get the remote access settings of the daemon."""
        return await self._execute(_ops.remote_access())

    async def create_tls_client(self, req: TLSClientCreate | Mapping[str, Any]) -> TLSClientBundle:
        """Make a client bundle for a tcp:// host. See Client.create_tls_client."""
        return await self._execute(_ops.create_tls_client(req))

    async def event_sinks(self) -> list[EventSink]:
        """List the event sinks."""
        return await self._execute(_ops.event_sinks())

    async def put_event_sink_credential(
        self, name: str, cred: EventSinkCredential | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> None:
        """Set the credential of an event sink."""
        await self._retry(lambda key: _ops.put_event_sink_credential(name, cred, key), idempotency_key)

    async def driver_plugins(self) -> list[DriverPlugin]:
        """List the driver plugins."""
        return await self._execute(_ops.driver_plugins())

    async def list_skills(self) -> list[Skill]:
        """List the skills on the host. Their texts are untrusted."""
        return await self._execute(_ops.list_skills())

    async def add_skill(
        self,
        body: AsyncBody,
        *,
        source: str,
        name: str | None = None,
        commit: str | None = None,
        ref: str | None = None,
        path: str | None = None,
        scope: str | None = None,
        workspace: str | None = None,
        agents: Iterable[str] | None = None,
        replace: bool = False,
    ) -> Skill:
        """Add a skill, or replace one. See Client.add_skill."""
        kw = _ops.add_skill(source, name, commit, ref, path, scope, workspace, agents, replace)
        kw["content"] = _async_body(body)
        return await self._execute(Call(kw, 200, Skill.from_dict))

    async def remove_skill(self, name: str, *, scope: str | None = None, workspace: str | None = None) -> None:
        """Remove a skill."""
        await self._execute(_ops.remove_skill(name, scope, workspace))

    async def list_agents(self, *, check: bool = False) -> list[AgentInfo]:
        """List the agents, with the version that a new sandbox gets. See Client.list_agents."""
        return await self._execute(_ops.list_agents(check))

    async def update_agent(
        self, name: str, version: str | None = None, *, idempotency_key: str | None = None
    ) -> Operation:
        """Start the operation that gives new sandboxes another version of an agent. See Client.update_agent."""
        return await self._retry(lambda key: _ops.update_agent(name, version, key), idempotency_key)

    async def agent(self, name: str) -> AgentInfo:
        """Get an agent. definition is the text of the agent file of the user."""
        return await self._execute(_ops.agent(name))

    async def add_agent(self, req: AgentAdd | Mapping[str, Any], *, idempotency_key: str | None = None) -> AgentInfo:
        """Add an agent from the text of an agent file."""
        return await self._retry(lambda key: _ops.add_agent(req, key), idempotency_key)

    async def remove_agent(self, name: str) -> None:
        """Remove the agent file of an agent."""
        await self._execute(_ops.remove_agent(name))

    async def check_model(self, req: ModelCheck | Mapping[str, Any]) -> ModelCheckResult:
        """Check the model server of a new sandbox. With list_only, get the models of the server."""
        return await self._execute(_ops.check_model(req))

    async def list_kits(self) -> list[Kit]:
        """List the kits in the kit store."""
        return await self._execute(_ops.list_kits())

    async def pull_kit(self, ref: str, *, idempotency_key: str | None = None) -> Operation:
        """Start the operation that pulls a kit."""
        return await self._retry(lambda key: _ops.pull_kit(ref, key), idempotency_key)

    async def inspect_kit(
        self, req: KitInspectRequest | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> KitInspection:
        """Read a kit and tell what it asks for."""
        return await self._retry(lambda key: _ops.inspect_kit(req, key), idempotency_key)

    async def remove_kit(self, id: str) -> None:
        """Remove a kit from the kit store."""
        await self._execute(_ops.remove_kit(id))

    async def list_kit_grants(self) -> list[KitGrant]:
        """List the kit grants."""
        return await self._execute(_ops.list_kit_grants())

    async def put_kit_grant(
        self, req: KitGrantRequest | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> KitGrant:
        """Set a kit grant."""
        return await self._retry(lambda key: _ops.put_kit_grant(req, key), idempotency_key)

    async def delete_kit_grant(self, id: str) -> None:
        """Remove a kit grant."""
        await self._execute(_ops.delete_kit_grant(id))

    async def list_host_mounts(self, *, ref: str | None = None) -> list[HostMount]:
        """List the host mounts of the kits."""
        return await self._execute(_ops.list_host_mounts(ref))

    async def remove_host_mount(self, id: str) -> None:
        """Remove a host mount of a kit."""
        await self._execute(_ops.remove_host_mount(id))

    async def list_volumes(self, *, sandbox: str | None = None, name: str | None = None) -> list[Volume]:
        """List the volumes of the kits."""
        return await self._execute(_ops.list_volumes(sandbox, name))

    async def remove_volume(self, name: str, *, sandbox: str | None = None) -> None:
        """Remove a volume."""
        await self._execute(_ops.remove_volume(name, sandbox))

    async def list_package_caches(self) -> list[PackageCache]:
        """List the package caches that sandboxes share."""
        return await self._execute(_ops.list_package_caches())

    async def remove_package_cache(self, id: str) -> None:
        """Remove a package cache and its files."""
        await self._execute(_ops.remove_package_cache(id))

    async def list_history(
        self, *, workspace: str | None = None, agent: str | None = None, sandbox: str | None = None
    ) -> list[HistoryEntry]:
        """List the conversations of the agents that the daemon keeps. See Client.list_history."""
        return await self._execute(_ops.list_history(workspace, agent, sandbox))

    async def remove_history(self, id: str) -> None:
        """Remove a conversation from the host. The call does not change a sandbox."""
        await self._execute(_ops.remove_history(id))

    async def history_transcript(self, id: str) -> AsyncByteStream:
        """Return a conversation as Markdown (UTF-8). See Client.history_transcript."""
        return await self._open_stream(_ops.history_transcript(id))

    async def history_files(self, id: str) -> AsyncByteStream:
        """Return the files of a conversation as a tar stream. See Client.history_files."""
        return await self._open_stream(_ops.history_files(id))

    async def restore_history(self, id: str, sandbox: str) -> None:
        """Copy a conversation to a running sandbox with the same agent. See Client.restore_history."""
        await self._execute(_ops.restore_history(id, sandbox))

    async def usage(
        self, *, since: datetime.datetime | None = None, by: str | None = None, sandbox: str | None = None
    ) -> UsageReport:
        """Return the tokens and the estimated cost of the agents. See Client.usage."""
        return await self._execute(_ops.usage(since, by, sandbox))

    async def sandbox_budget(self, id: str) -> BudgetStatus:
        """Return the budget of a sandbox and its use."""
        return await self._execute(_ops.sandbox_budget(id))

    async def put_sandbox_budget(self, id: str, budget: Budget | Mapping[str, Any]) -> BudgetStatus:
        """Give a sandbox its own budget. See Client.put_sandbox_budget."""
        return await self._execute(_ops.put_sandbox_budget(id, budget))

    async def delete_sandbox_budget(self, id: str) -> BudgetStatus:
        """Remove the budget of a sandbox itself. The budget of the settings applies again."""
        return await self._execute(_ops.delete_sandbox_budget(id))

    async def check_sandbox_guards(self, id: str) -> list[GuardAlert]:
        """Give the new alerts of the workspace guards for a sandbox. See Client.check_sandbox_guards."""
        return await self._execute(_ops.check_sandbox_guards(id))

    async def list_guard_alerts(self, *, sandbox: str | None = None, closed: bool | None = None) -> list[GuardAlert]:
        """List the alerts of the workspace guards, the newest first."""
        return await self._execute(_ops.list_guard_alerts(sandbox, closed))

    async def guard_alert(self, id: str) -> GuardChange:
        """Get an alert with its change. The text comes from the sandbox."""
        return await self._execute(_ops.guard_alert(id))

    async def restore_guard_alert(self, id: str) -> GuardAlert:
        """Put the copy of an alert back. See Client.restore_guard_alert."""
        return await self._execute(_ops.restore_guard_alert(id))

    async def accept_guard_alert(self, id: str) -> GuardAlert:
        """Close an alert, and change no file."""
        return await self._execute(_ops.accept_guard_alert(id))

    async def delete_guard_alert(self, id: str) -> None:
        """Delete an alert and its copy."""
        await self._execute(_ops.delete_guard_alert(id))

    async def list_tokens(self) -> list[Token]:
        """List the API tokens, with no values."""
        return await self._execute(_ops.list_tokens())

    async def create_token(self, req: TokenCreate | Mapping[str, Any]) -> TokenCreated:
        """Make an API token. See Client.create_token."""
        return await self._execute(_ops.create_token(req))

    async def delete_token(self, id: str) -> None:
        """Remove an API token."""
        await self._execute(_ops.delete_token(id))

    async def list_mcp_servers(self, *, scope: str | None = None, sandbox: str | None = None) -> list[McpServer]:
        """List the MCP servers."""
        return await self._execute(_ops.list_mcp_servers(scope, sandbox))

    async def mcp_server(self, scope: str, name: str) -> McpServer:
        """Get an MCP server."""
        return await self._execute(_ops.mcp_server(scope, name))

    async def put_mcp_server(
        self, scope: str, name: str, spec: McpServerSpec | Mapping[str, Any], *, idempotency_key: str | None = None
    ) -> McpServer:
        """Add or change an MCP server."""
        return await self._retry(lambda key: _ops.put_mcp_server(scope, name, spec, key), idempotency_key)

    async def delete_mcp_server(self, scope: str, name: str) -> None:
        """Remove an MCP server."""
        await self._execute(_ops.delete_mcp_server(scope, name))

    async def approve_mcp_server(self, scope: str, name: str, *, idempotency_key: str | None = None) -> McpServer:
        """Approve an MCP server."""
        return await self._retry(lambda key: _ops.approve_mcp_server(scope, name, key), idempotency_key)

    async def start_mcp_login(
        self,
        scope: str,
        name: str,
        req: McpLoginRequest | Mapping[str, Any],
        *,
        idempotency_key: str | None = None,
    ) -> Operation:
        """Start the operation of a login for an MCP server."""
        return await self._retry(lambda key: _ops.start_mcp_login(scope, name, req, key), idempotency_key)

    async def delete_mcp_login(self, scope: str, name: str) -> None:
        """Remove the login of an MCP server."""
        await self._execute(_ops.delete_mcp_login(scope, name))

    async def org_policy(self) -> OrgPolicy:
        """Get the organisation policy."""
        return await self._execute(_ops.org_policy())

    async def reload_org_policy(self, *, idempotency_key: str | None = None) -> OrgPolicy:
        """Read the organisation policy file again."""
        return await self._retry(lambda key: _ops.reload_org_policy(key), idempotency_key)
