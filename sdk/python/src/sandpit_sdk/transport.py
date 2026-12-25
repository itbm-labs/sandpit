"""Select the daemon and make the connections to it.

The transports connect to a Unix socket, to a named pipe on Windows, to a
tcp:// host with mutual TLS 1.3, or to an ssh:// host through the ssh
program of the system (see sandpit_sdk.transport_ssh). They send each request
to the daemon of the host, whatever the host in the URL of the request,
and they refuse a request for another origin. They remove the Origin
header and the Sec-Fetch-* headers, because the daemon refuses the
requests of web browsers. They add the token only to the requests for the
daemon.
"""

from __future__ import annotations

import contextlib
import select
import socket
import ssl
import sys
import time
from collections.abc import AsyncIterable, AsyncIterator, Iterable, Iterator
from typing import Any, Final, NoReturn

import anyio
import anyio.to_thread
import httpcore2
import httpx2

from .errors import HostError, RequestError, SDKError, UnreachableError
from .host import PIPE_PREFIX, DaemonHost, format_host, parse_host, url_host
from .paths import PathEnv, check_runtime_dir, default_socket, runtime_dir
from .peercred import check_daemon_peer
from .text import trim_space
from .tls import check_token
from .transport_ssh import (
    DEFAULT_SSH_COMMAND,
    MAX_SSH_CONNECTIONS,
    MAX_SSH_IDLE,
    AsyncSSHStream,
    SSHDialer,
)

__all__ = [
    "DEFAULT_MAX_RESPONSE_BYTES",
    "IDLE_TIMEOUT",
    "LOCAL_BASE_URL",
    "LOCAL_DIAL_TIMEOUT",
    "MAX_ERROR_BODY",
    "MAX_RESPONSE_BYTES_EXTENSION",
    "TLS_DIAL_TIMEOUT",
    "AsyncDaemonTransport",
    "DaemonTransport",
    "base_url",
    "is_browser_header",
    "resolve_host",
]

LOCAL_DIAL_TIMEOUT: Final = 5.0
"""The time limit of a connection to a local socket, in seconds."""

TLS_DIAL_TIMEOUT: Final = 15.0
"""The time limit of a TLS connection to a tcp:// host, with the TLS handshake, in seconds."""

IDLE_TIMEOUT: Final = 30.0
"""The time that an idle connection stays open, in seconds."""

LOCAL_BASE_URL: Final = "http://sandpitd"
"""The base URL of the API on a local socket: the transport ignores the host name."""

MAX_ERROR_BODY: Final = 64 * 1024
"""The largest error answer that the transport reads, in bytes. The Go SDK reads the same."""

DEFAULT_MAX_RESPONSE_BYTES: Final = 64 * 1024 * 1024
"""The default limit of an answer, in bytes (64 MiB)."""

MAX_RESPONSE_BYTES_EXTENSION: Final = "sandpit.max_response_bytes"
"""The request extension that sets the limit of the answer, in bytes.

None removes the limit, for example for a stream. With no extension, the
transport uses its default limit. An error answer stops at MAX_ERROR_BODY
bytes when a limit applies.
"""


def resolve_host(host: str = "", paths: PathEnv | None = None) -> DaemonHost:
    """Select the daemon for a host value.

    An empty value selects the local daemon: the socket in the runtime
    folder, or the named pipe of the user on Windows (see
    sandpit_sdk.paths.default_socket). Then resolve_host checks the runtime
    folder (see sandpit_sdk.paths.check_runtime_dir). Another value must have
    one of the forms of parse_host: unix://, an absolute path, npipe://
    (Windows), ssh:// or tcp://.

    resolve_host does not connect to the daemon.
    """
    if trim_space(host) == "":
        check_runtime_dir(runtime_dir(paths), paths)
        return DaemonHost("local", socket=default_socket(paths))
    return parse_host(host, platform=paths.platform if paths else None)


def base_url(h: DaemonHost) -> str:
    """Return the URL of the API for a host, with no path.

    The URL is "http://sandpitd" for a local socket and an ssh:// host,
    and "https://host:port" for a tcp:// host.
    """
    return f"https://{url_host(h.hostname, h.port)}" if h.kind == "tcp" else LOCAL_BASE_URL


def is_browser_header(name: str | bytes) -> bool:
    """Tell if name is a request header of a web browser: Origin or a Sec-Fetch-* header.

    The daemon refuses a request with one of these headers (403 forbidden).
    """
    n = name.decode("latin-1") if isinstance(name, bytes) else name
    n = n.lower()
    return n == "origin" or n.startswith("sec-fetch-")


def _cause(err: BaseException) -> BaseException:
    return err.__cause__ or err


def _restore_cause(err: UnreachableError) -> None:
    # httpcore2 raises the errors of a connection again "from None", which
    # removes __cause__. Set it again, so that __cause__ has the error of
    # the connection, for example an SSHError.
    if err.__cause__ is None and err._cause is not None:
        err.__cause__ = err._cause


def _map_error(err: BaseException, display: str) -> SDKError:
    # Map an error of httpcore2 to an error of the SDK. The text never has
    # a part of a header or a body: the errors of the HTTP parser can have
    # them, so the text of these errors is fixed.
    if isinstance(err, (httpcore2.ConnectError, httpcore2.ConnectTimeout)):
        return UnreachableError(display, _cause(err))
    if isinstance(err, httpcore2.PoolTimeout):
        return RequestError("no connection to the daemon was free within the time limit")
    if isinstance(err, httpcore2.ReadTimeout):
        return RequestError("the daemon did not answer within the time limit")
    if isinstance(err, httpcore2.WriteTimeout):
        return RequestError("the request to the daemon did not finish within the time limit")
    if isinstance(err, (httpcore2.ReadError, httpcore2.WriteError)):
        cause = _cause(err)
        text = cause.strerror if isinstance(cause, OSError) and cause.strerror else type(cause).__name__
        return RequestError(f"request to the Sandpit daemon failed: {text.lower()}", retryable=True)
    if isinstance(err, httpcore2.RemoteProtocolError):
        text = str(err).lower()
        if "disconnected" in text or "peer closed connection" in text:
            return RequestError(
                "request to the Sandpit daemon failed: the daemon closed the connection", retryable=True
            )
        return RequestError("the answer of the daemon is not valid HTTP")
    if isinstance(err, httpcore2.LocalProtocolError):
        return RequestError("the request is not valid HTTP")
    return RequestError(f"request to the Sandpit daemon failed: {type(err).__name__}")


def _raise_mapped(err: BaseException, display: str) -> NoReturn:
    # Raise the SDK error for an error of httpcore2. The text of an error of
    # the HTTP parser can have a part of a header or a body, so only an
    # OSError stays as the cause.
    mapped = _map_error(err, display)
    cause = _cause(err)
    if isinstance(cause, OSError):
        raise mapped from cause
    raise mapped from None


_HTTPCORE_ERRORS = (
    httpcore2.TimeoutException,
    httpcore2.NetworkError,
    httpcore2.ProtocolError,
    httpcore2.UnsupportedProtocol,
)


class _Base:
    # The parts that DaemonTransport and AsyncDaemonTransport share.

    def __init__(
        self,
        host: DaemonHost,
        tls: ssl.SSLContext | None,
        token: str,
        max_response_bytes: int | None,
        servername: str | None,
        ssh_command: str | None,
    ) -> None:
        if host.kind == "tcp" and tls is None:
            raise HostError(
                "a tcp:// daemon host needs a client certificate: "
                "use the tls_bundle or the tls option, or SANDPIT_TLS_BUNDLE"
            )
        # Check the token here too: a token that is not visible ASCII would
        # make the header fail later with an error that holds the token.
        check_token(token)
        self._host = host
        self._display = host.socket if host.kind == "local" else format_host(host)
        self._tls = tls if host.kind == "tcp" else None
        self._base = httpx2.URL(base_url(host))
        self.__token = token
        self._limit = max_response_bytes if max_response_bytes and max_response_bytes > 0 else None
        self._servername = servername
        self._timeout = TLS_DIAL_TIMEOUT if host.kind == "tcp" else LOCAL_DIAL_TIMEOUT
        self._ssh = SSHDialer(host, ssh_command or DEFAULT_SSH_COMMAND) if host.kind == "ssh" else None

    def _pool_limits(self, max_connections: int) -> dict[str, Any]:
        # An ssh:// host has at most 4 ssh processes, and 2 idle ones. The
        # WebSockets of attach and SSH use the connections of the pool too,
        # so the pool counts each ssh process.
        if self._ssh is not None:
            return {
                "max_connections": min(max_connections, MAX_SSH_CONNECTIONS),
                "max_keepalive_connections": MAX_SSH_IDLE,
            }
        return {"max_connections": max_connections}

    def _pool_timeout(self, err: httpcore2.PoolTimeout) -> NoReturn:
        if self._ssh is not None:
            raise UnreachableError(
                self._display, f"all {MAX_SSH_CONNECTIONS} ssh connections of the client are in use"
            ) from None
        _raise_mapped(err, self._display)

    def __repr__(self) -> str:
        return f"{type(self).__name__}({self._display!r})"

    def _request(self, request: httpx2.Request, content: Any) -> httpcore2.Request:
        url = request.url
        if (
            url.scheme != self._base.scheme
            or url.host != self._base.host
            or (url.port or _default_port(url.scheme)) != (self._base.port or _default_port(self._base.scheme))
        ):
            raise RequestError("the request is not for the daemon: use a path of the API")
        headers = [(k, v) for k, v in request.headers.raw if not is_browser_header(k)]
        if self.__token and not any(k.lower() == b"authorization" for k, _ in headers):
            headers.append((b"Authorization", f"Bearer {self.__token}".encode("ascii")))
        extensions = dict(request.extensions)
        if self._servername:
            extensions["sni_hostname"] = self._servername
        return httpcore2.Request(
            method=request.method,
            url=httpcore2.URL(scheme=url.raw_scheme, host=url.raw_host, port=url.port, target=url.raw_path),
            headers=headers,
            content=content,
            extensions=extensions,
        )

    def _body_limit(self, request: httpx2.Request, status: int) -> int | None:
        limit = request.extensions.get(MAX_RESPONSE_BYTES_EXTENSION, self._limit)
        if limit is None:
            return None
        if 200 <= status < 300:
            return int(limit)
        return min(int(limit), MAX_ERROR_BODY)


def _default_port(scheme: str) -> int:
    return 443 if scheme == "https" else 80


def _over(limit: int) -> RequestError:
    return RequestError(f"the answer of the daemon is larger than {limit} bytes")


class _SyncBody(httpx2.SyncByteStream):
    # The body of an answer, with the limit and the error mapping.

    def __init__(self, stream: Iterable[bytes], limit: int | None, ok: bool, display: str) -> None:
        self._stream = stream
        self._limit = limit
        self._ok = ok
        self._display = display

    def __iter__(self) -> Iterator[bytes]:
        n = 0
        try:
            for chunk in self._stream:
                if self._limit is not None and n + len(chunk) > self._limit:
                    if self._ok:
                        raise _over(self._limit)
                    if self._limit > n:
                        yield chunk[: self._limit - n]
                    return
                n += len(chunk)
                yield chunk
        except _HTTPCORE_ERRORS as err:
            _raise_mapped(err, self._display)
        except UnreachableError as err:
            _restore_cause(err)
            raise

    def close(self) -> None:
        close = getattr(self._stream, "close", None)
        if close is not None:
            try:
                close()
            except _HTTPCORE_ERRORS as err:
                _raise_mapped(err, self._display)


class _AsyncBody(httpx2.AsyncByteStream):
    def __init__(self, stream: AsyncIterable[bytes], limit: int | None, ok: bool, display: str) -> None:
        self._stream = stream
        self._limit = limit
        self._ok = ok
        self._display = display

    async def __aiter__(self) -> AsyncIterator[bytes]:
        n = 0
        try:
            async for chunk in self._stream:
                if self._limit is not None and n + len(chunk) > self._limit:
                    if self._ok:
                        raise _over(self._limit)
                    if self._limit > n:
                        yield chunk[: self._limit - n]
                    return
                n += len(chunk)
                yield chunk
        except _HTTPCORE_ERRORS as err:
            _raise_mapped(err, self._display)
        except UnreachableError as err:
            _restore_cause(err)
            raise

    async def aclose(self) -> None:
        close = getattr(self._stream, "aclose", None)
        if close is not None:
            try:
                await close()
            except _HTTPCORE_ERRORS as err:
                _raise_mapped(err, self._display)


class _ConnBody:
    # The body of an answer on a connection out of the pool. httpcore2
    # keeps such a connection open after a full answer, so close also
    # closes the connection.

    def __init__(self, stream: Iterable[bytes], conn: httpcore2.HTTPConnection) -> None:
        self._stream = stream
        self._conn = conn

    def __iter__(self) -> Iterator[bytes]:
        yield from self._stream

    def close(self) -> None:
        try:
            close = getattr(self._stream, "close", None)
            if close is not None:
                close()
        finally:
            self._conn.close()


class _AsyncConnBody:
    # The async form of _ConnBody.

    def __init__(self, stream: AsyncIterable[bytes], conn: httpcore2.AsyncHTTPConnection) -> None:
        self._stream = stream
        self._conn = conn

    async def __aiter__(self) -> AsyncIterator[bytes]:
        async for chunk in self._stream:
            yield chunk

    async def aclose(self) -> None:
        try:
            close = getattr(self._stream, "aclose", None)
            if close is not None:
                await close()
        finally:
            with anyio.CancelScope(shield=True):
                await self._conn.aclose()


class _PipeStream(httpcore2.NetworkStream):
    # A connection to the named pipe of the daemon on Windows.

    def __init__(self, pipe: Any) -> None:
        self._pipe = pipe

    def read(self, max_bytes: int, timeout: float | None = None) -> bytes:
        try:
            data: bytes = self._pipe.read(max_bytes)
        except OSError as err:
            raise httpcore2.ReadError(err) from err
        return data

    def write(self, buffer: bytes, timeout: float | None = None) -> None:
        try:
            self._pipe.write(buffer)
        except OSError as err:
            raise httpcore2.WriteError(err) from err

    def close(self) -> None:
        self._pipe.close()

    def get_extra_info(self, info: str) -> Any:
        return None


class _AsyncPipeStream(httpcore2.AsyncNetworkStream):
    # A connection to the named pipe of the daemon on Windows. The reads and
    # the writes run in a worker thread.

    def __init__(self, pipe: Any) -> None:
        self._pipe = _PipeStream(pipe)

    async def read(self, max_bytes: int, timeout: float | None = None) -> bytes:
        return await anyio.to_thread.run_sync(self._pipe.read, max_bytes)

    async def write(self, buffer: bytes, timeout: float | None = None) -> None:
        await anyio.to_thread.run_sync(self._pipe.write, buffer)

    async def aclose(self) -> None:
        await anyio.to_thread.run_sync(self._pipe.close)

    def get_extra_info(self, info: str) -> Any:
        return None


class _UnixStream(httpcore2.NetworkStream):
    # A connection to a Unix socket. The Unix socket stream of httpcore2
    # does not close the socket when the connection fails, so the SDK makes
    # the connection itself.

    def __init__(self, sock: socket.socket) -> None:
        self._sock = sock

    def read(self, max_bytes: int, timeout: float | None = None) -> bytes:
        try:
            self._sock.settimeout(timeout)
            return self._sock.recv(max_bytes)
        except TimeoutError as err:
            raise httpcore2.ReadTimeout(err) from err
        except OSError as err:
            raise httpcore2.ReadError(err) from err

    def write(self, buffer: bytes, timeout: float | None = None) -> None:
        if not buffer:
            return
        try:
            self._sock.settimeout(timeout)
            self._sock.sendall(buffer)
        except TimeoutError as err:
            raise httpcore2.WriteTimeout(err) from err
        except OSError as err:
            raise httpcore2.WriteError(err) from err

    def close(self) -> None:
        self._sock.close()

    def abort(self) -> None:
        # Wake a read or a write that waits in another thread.
        with contextlib.suppress(OSError):
            self._sock.shutdown(socket.SHUT_RDWR)

    def get_extra_info(self, info: str) -> Any:
        if info == "sandpit.abort":
            return self.abort
        if info == "socket":
            return self._sock
        if info == "is_readable":
            # True when a read would not wait: the daemon sent data or
            # closed the connection. httpcore2 then does not use the idle
            # connection again.
            return _is_readable(self._sock)
        return None


def _is_readable(sock: socket.socket) -> bool:
    # Tell if a read on sock would not wait. poll works for each file
    # descriptor. select works only for a descriptor below FD_SETSIZE
    # (1024 on Linux), so a process with many open files cannot use it.
    fd = sock.fileno()
    if fd < 0:
        return True
    if sys.platform == "win32" or not hasattr(select, "poll"):
        readable, _, _ = select.select([fd], [], [], 0)
        return bool(readable)
    p = select.poll()
    p.register(fd, select.POLLIN)
    return bool(p.poll(0))


def _connect_unix(path: str, timeout: float | None) -> _UnixStream:
    if sys.platform == "win32":
        raise UnreachableError(path, "the SDK uses a named pipe on Windows")
    sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        sock.settimeout(timeout)
        sock.connect(path)
    except TimeoutError as err:
        sock.close()
        raise httpcore2.ConnectTimeout(err) from err
    except OSError as err:
        sock.close()
        raise httpcore2.ConnectError(err) from err
    except BaseException:
        sock.close()
        raise
    return _UnixStream(sock)


def _open_pipe(name: str, timeout: float | None) -> Any:
    if sys.platform != "win32":
        raise UnreachableError(name, "a named pipe works only on Windows")
    if name[: len(PIPE_PREFIX)].lower() != PIPE_PREFIX:
        # Python has no AF_UNIX sockets on Windows. Do not open another
        # path as a file.
        raise UnreachableError(name, "on Windows the SDK connects only to a named pipe (npipe://)")
    from . import _winsec

    return _winsec.open_daemon_pipe(name, timeout)


class _SyncBackend(httpcore2.NetworkBackend):
    # Connect to the daemon of the host, whatever the address that
    # httpcore2 asks for, and check the peer of a local socket. For an
    # ssh:// host, each connection is a new ssh process.

    def __init__(self, host: DaemonHost, uid: int | None, timeout: float, ssh: SSHDialer | None) -> None:
        self._host = host
        self._uid = uid
        self._timeout = timeout
        self._ssh = ssh
        self._base = httpcore2.SyncBackend()

    def connect_tcp(
        self,
        host: str,
        port: int,
        timeout: float | None = None,
        local_address: str | None = None,
        socket_options: Iterable[Any] | None = None,
    ) -> httpcore2.NetworkStream:
        return self._dial(timeout)

    def connect_unix_socket(
        self, path: str, timeout: float | None = None, socket_options: Iterable[Any] | None = None
    ) -> httpcore2.NetworkStream:
        return self._dial(timeout)

    def sleep(self, seconds: float) -> None:
        time.sleep(seconds)

    def _dial(self, timeout: float | None) -> httpcore2.NetworkStream:
        h = self._host
        if self._ssh is not None:
            stream: httpcore2.NetworkStream = self._ssh.dial()
            return stream
        t = timeout if timeout is not None else self._timeout
        if h.kind == "local" and sys.platform == "win32":
            return _PipeStream(_open_pipe(h.socket, t))
        try:
            if h.kind == "local":
                stream = _connect_unix(h.socket, t)
            else:
                return self._base.connect_tcp(h.hostname, int(h.port), timeout=t)
        except (httpcore2.ConnectError, httpcore2.ConnectTimeout) as err:
            raise UnreachableError(h.socket or format_host(h), _cause(err)) from err
        try:
            check_daemon_peer(stream.get_extra_info("socket"), self._uid)
        except BaseException:
            stream.close()
            raise
        return stream


class _AsyncBackend(httpcore2.AsyncNetworkBackend):
    def __init__(self, host: DaemonHost, uid: int | None, timeout: float, ssh: SSHDialer | None) -> None:
        self._host = host
        self._uid = uid
        self._timeout = timeout
        self._ssh = ssh
        self._base = httpcore2.AnyIOBackend()

    async def connect_tcp(
        self,
        host: str,
        port: int,
        timeout: float | None = None,
        local_address: str | None = None,
        socket_options: Iterable[Any] | None = None,
    ) -> httpcore2.AsyncNetworkStream:
        return await self._dial(timeout)

    async def connect_unix_socket(
        self, path: str, timeout: float | None = None, socket_options: Iterable[Any] | None = None
    ) -> httpcore2.AsyncNetworkStream:
        return await self._dial(timeout)

    async def sleep(self, seconds: float) -> None:
        await anyio.sleep(seconds)

    async def _dial(self, timeout: float | None) -> httpcore2.AsyncNetworkStream:
        h = self._host
        if self._ssh is not None:
            ssh_stream: AsyncSSHStream = await self._ssh.dial_async()
            return ssh_stream
        t = timeout if timeout is not None else self._timeout
        if h.kind == "local" and sys.platform == "win32":
            pipe = await anyio.to_thread.run_sync(_open_pipe, h.socket, t)
            return _AsyncPipeStream(pipe)
        try:
            if h.kind == "local":
                stream = await self._base.connect_unix_socket(h.socket, timeout=t)
            else:
                return await self._base.connect_tcp(h.hostname, int(h.port), timeout=t)
        except (httpcore2.ConnectError, httpcore2.ConnectTimeout) as err:
            raise UnreachableError(h.socket or format_host(h), _cause(err)) from err
        try:
            check_daemon_peer(stream.get_extra_info("socket"), self._uid)
        except BaseException:
            await stream.aclose()
            raise
        return stream


class DaemonTransport(_Base, httpx2.BaseTransport):
    """The httpx2 transport that sends each request to the daemon of a host.

    For a local socket on Linux and macOS, it checks the process at the
    other end of each new connection: the user of this process (or uid),
    or root. On Windows, it checks the process on the named pipe: the user
    of this process, with all the access of the user. For a tcp:// host,
    it uses TLS 1.3 only, with the client certificate of tls, and it checks
    the server certificate.

    For an ssh:// host, each connection is a new process of the ssh
    program (ssh_command, default "ssh") that runs "sandpit system
    dial-stdio" on the server. At most 4 ssh processes run, and at most 2
    stay idle. ssh must log in with no prompt: the SDK runs it with
    BatchMode=yes. When ssh fails before the daemon answers, the transport
    raises an UnreachableError whose ``__cause__`` is an SSHError.
    """

    def __init__(
        self,
        host: DaemonHost,
        *,
        tls: ssl.SSLContext | None = None,
        token: str = "",
        uid: int | None = None,
        max_response_bytes: int | None = DEFAULT_MAX_RESPONSE_BYTES,
        servername: str | None = None,
        max_connections: int = 10,
        ssh_command: str | None = None,
    ) -> None:
        super().__init__(host, tls, token, max_response_bytes, servername, ssh_command)
        self._backend = _SyncBackend(host, uid, self._timeout, self._ssh)
        self._pool = httpcore2.ConnectionPool(
            ssl_context=self._tls,
            keepalive_expiry=IDLE_TIMEOUT,
            network_backend=self._backend,
            **self._pool_limits(max_connections),
        )

    def _send(self, req: httpcore2.Request, upgrade: bool) -> httpcore2.Response:
        try:
            if upgrade and self._ssh is None:
                # A WebSocket keeps its connection for a long time, so it
                # has its own connection out of the pool. For an ssh://
                # host, the pool counts the ssh processes.
                conn = httpcore2.HTTPConnection(
                    origin=req.url.origin, ssl_context=self._tls, network_backend=self._backend
                )
                try:
                    resp = conn.handle_request(req)
                except BaseException:
                    conn.close()
                    raise
                assert isinstance(resp.stream, Iterable)
                resp.stream = _ConnBody(resp.stream, conn)
                return resp
            return self._pool.handle_request(req)
        except httpcore2.PoolTimeout as err:
            self._pool_timeout(err)
        except _HTTPCORE_ERRORS as err:
            _raise_mapped(err, self._display)
        except UnreachableError as err:
            _restore_cause(err)
            raise

    def _upgrade(self, request: httpx2.Request) -> httpcore2.Response:
        # Send a request for a WebSocket, and return the answer of
        # httpcore2. After a 101 answer, the extension "network_stream" is
        # the connection. Close the answer to close the connection.
        assert isinstance(request.stream, httpx2.SyncByteStream)
        return self._send(self._request(request, request.stream), True)

    def handle_request(self, request: httpx2.Request) -> httpx2.Response:
        assert isinstance(request.stream, httpx2.SyncByteStream)
        resp = self._send(self._request(request, request.stream), False)
        assert isinstance(resp.stream, Iterable)
        return httpx2.Response(
            status_code=resp.status,
            headers=resp.headers,
            stream=_SyncBody(
                resp.stream, self._body_limit(request, resp.status), 200 <= resp.status < 300, self._display
            ),
            extensions=resp.extensions,
        )

    def close(self) -> None:
        self._pool.close()


class AsyncDaemonTransport(_Base, httpx2.AsyncBaseTransport):
    """The async form of DaemonTransport, for httpx2.AsyncClient."""

    def __init__(
        self,
        host: DaemonHost,
        *,
        tls: ssl.SSLContext | None = None,
        token: str = "",
        uid: int | None = None,
        max_response_bytes: int | None = DEFAULT_MAX_RESPONSE_BYTES,
        servername: str | None = None,
        max_connections: int = 10,
        ssh_command: str | None = None,
    ) -> None:
        super().__init__(host, tls, token, max_response_bytes, servername, ssh_command)
        self._backend = _AsyncBackend(host, uid, self._timeout, self._ssh)
        self._pool = httpcore2.AsyncConnectionPool(
            ssl_context=self._tls,
            keepalive_expiry=IDLE_TIMEOUT,
            network_backend=self._backend,
            **self._pool_limits(max_connections),
        )

    async def _send(self, req: httpcore2.Request, upgrade: bool) -> httpcore2.Response:
        try:
            if upgrade and self._ssh is None:
                conn = httpcore2.AsyncHTTPConnection(
                    origin=req.url.origin, ssl_context=self._tls, network_backend=self._backend
                )
                try:
                    resp = await conn.handle_async_request(req)
                except BaseException:
                    await conn.aclose()
                    raise
                assert isinstance(resp.stream, AsyncIterable)
                resp.stream = _AsyncConnBody(resp.stream, conn)
                return resp
            return await self._pool.handle_async_request(req)
        except httpcore2.PoolTimeout as err:
            self._pool_timeout(err)
        except _HTTPCORE_ERRORS as err:
            _raise_mapped(err, self._display)
        except UnreachableError as err:
            _restore_cause(err)
            raise

    async def _upgrade(self, request: httpx2.Request) -> httpcore2.Response:
        # See DaemonTransport._upgrade.
        assert isinstance(request.stream, httpx2.AsyncByteStream)
        return await self._send(self._request(request, request.stream), True)

    async def handle_async_request(self, request: httpx2.Request) -> httpx2.Response:
        assert isinstance(request.stream, httpx2.AsyncByteStream)
        resp = await self._send(self._request(request, request.stream), False)
        assert isinstance(resp.stream, AsyncIterable)
        return httpx2.Response(
            status_code=resp.status,
            headers=resp.headers,
            stream=_AsyncBody(
                resp.stream, self._body_limit(request, resp.status), 200 <= resp.status < 300, self._display
            ),
            extensions=resp.extensions,
        )

    async def aclose(self) -> None:
        await self._pool.aclose()
