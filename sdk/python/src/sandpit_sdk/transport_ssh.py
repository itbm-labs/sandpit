"""The transport of an ssh:// host.

For each HTTP connection, the SDK runs the ssh program of the system with
the command "sandpit system dial-stdio" on the server. dial-stdio joins its
stdin and its stdout to the remote socket of the daemon. The SDK sends HTTP
over the stdin and the stdout of ssh, as the Go SDK does.

The SDK runs ssh with an argument list and never with a shell. The
arguments are ``-o BatchMode=yes [-p PORT] -- [user@]host sandpit system
dial-stdio [--socket PATH]`` (see sandpit_sdk.host.dial_stdio_args). The host
parser refuses a user or a host that starts with "-", so no part of the
host can be an option of ssh.
"""

from __future__ import annotations

import collections
import contextlib
import os
import select
import signal
import subprocess
import sys
import threading
import time
from typing import IO, Any, Final

import anyio
import anyio.to_thread
import httpcore2

from .errors import SSHError, UnreachableError
from .host import DaemonHost, dial_stdio_args, format_host
from .text import clean_lines

__all__ = [
    "DEFAULT_SSH_COMMAND",
    "MAX_SSH_COMMAND",
    "MAX_SSH_CONNECTIONS",
    "MAX_SSH_IDLE",
    "SSH_EXIT_WAIT",
    "SSH_SLOT_WAIT",
    "SSH_STDERR_TAIL",
    "check_ssh_command",
]

DEFAULT_SSH_COMMAND: Final = "ssh"
"""The ssh program when the client has no ssh_command and no SANDPIT_SSH_COMMAND."""

MAX_SSH_CONNECTIONS: Final = 4
"""The largest number of ssh processes of one client."""

MAX_SSH_IDLE: Final = 2
"""The largest number of idle ssh connections of one client."""

SSH_STDERR_TAIL: Final = 64 * 1024
"""The size of the end of the stderr of ssh that the client keeps for an error, in bytes."""

SSH_EXIT_WAIT: Final = 2.0
"""How long the client waits for ssh to exit after the end of its output,
or after a close before it stops ssh, in seconds."""

SSH_SLOT_WAIT: Final = 30.0
"""How long a request waits for a free ssh process, in seconds."""

MAX_SSH_COMMAND: Final = 4096
"""The longest path of the ssh program, in characters."""

# The size of each read from the stdout of ssh, and the most output that
# waits for a reader. When that much waits, the reader thread stops to
# read, so ssh and the daemon wait too.
_READ_SIZE = 64 * 1024
_MAX_WAITING = 256 * 1024


def check_ssh_command(path: str) -> None:
    """Check the path of the ssh program.

    The value is one program with no arguments: the SDK never splits it
    and never runs a shell. It raises a ValueError for a path that is too
    long or that has a control character.
    """
    if len(path) > MAX_SSH_COMMAND:
        raise ValueError("the path of the ssh program is too long")
    if any(ord(c) < 0x20 or ord(c) == 0x7F for c in path):
        raise ValueError("the path of the ssh program has a control character")


def _popen_options() -> dict[str, Any]:
    # Put each ssh process in its own process group. So a Ctrl-C in the
    # terminal goes to the program, which can then end its requests, and
    # not straight to its ssh connections.
    if sys.platform == "win32":
        return {"creationflags": subprocess.CREATE_NEW_PROCESS_GROUP}
    return {"process_group": 0}


def _kill(proc: subprocess.Popen[bytes]) -> None:
    # Stop ssh, and on Unix each other process of its process group. A
    # wrapper program that starts ssh as a child then does not leave that
    # ssh process behind.
    if sys.platform != "win32":
        with contextlib.suppress(OSError):
            os.killpg(proc.pid, signal.SIGKILL)
    with contextlib.suppress(OSError):
        proc.kill()


class _SSHProcess:
    """One ssh process and the threads that read its output.

    A thread reads the stdout of ssh into a buffer, a thread keeps the end
    of its stderr, and a thread waits for its exit. The readers of the
    connection take the bytes from the buffer, so a close from another
    thread can always wake them.
    """

    def __init__(self, command: str, args: list[str], display: str, done: Any) -> None:
        self._display = display
        self._done = done
        self._cond = threading.Condition()
        self._buf: collections.deque[bytes] = collections.deque()
        self._waiting = 0
        self._eof = False
        self._closed = False
        self._read_any = False
        self._stderr = bytearray()
        self._stderr_done = threading.Event()
        self._exited = threading.Event()
        self._write_lock = threading.Lock()
        self._proc = subprocess.Popen(
            [command, *args],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            bufsize=0,
            shell=False,
            **_popen_options(),
        )
        assert self._proc.stdin is not None and self._proc.stdout is not None and self._proc.stderr is not None
        self._stdin: IO[bytes] = self._proc.stdin
        self._stdin_fd = self._stdin.fileno()
        if sys.platform != "win32":
            os.set_blocking(self._stdin_fd, False)
        for target, name in (
            (self._read_stdout, "sandpit-ssh-stdout"),
            (self._read_stderr, "sandpit-ssh-stderr"),
            (self._wait, "sandpit-ssh-wait"),
        ):
            threading.Thread(target=target, name=name, daemon=True).start()

    # The threads.

    def _read_stdout(self) -> None:
        out = self._proc.stdout
        assert out is not None
        try:
            fd = out.fileno()
            while True:
                with self._cond:
                    while self._waiting >= _MAX_WAITING and not self._closed:
                        self._cond.wait()
                    if self._closed:
                        break
                try:
                    data = os.read(fd, _READ_SIZE)
                except OSError:
                    data = b""
                with self._cond:
                    if not data:
                        break
                    self._buf.append(data)
                    self._waiting += len(data)
                    self._cond.notify_all()
        finally:
            with self._cond:
                self._eof = True
                self._cond.notify_all()
            out.close()

    def _read_stderr(self) -> None:
        err = self._proc.stderr
        assert err is not None
        try:
            fd = err.fileno()
            while True:
                try:
                    data = os.read(fd, _READ_SIZE)
                except OSError:
                    return
                if not data:
                    return
                with self._cond:
                    self._stderr += data
                    if len(self._stderr) > SSH_STDERR_TAIL:
                        del self._stderr[: len(self._stderr) - SSH_STDERR_TAIL]
        finally:
            err.close()
            self._stderr_done.set()

    def _wait(self) -> None:
        self._proc.wait()
        self._exited.set()
        with self._cond:
            self._cond.notify_all()
        self._done()

    # The connection.

    def readable(self) -> bool:
        with self._cond:
            return bool(self._buf) or self._eof or self._closed

    def wait_readable(self, timeout: float | None) -> bool:
        # Wait until a read would not wait. It does not take bytes, so a
        # cancelled async reader loses no data.
        with self._cond:
            return self._cond.wait_for(lambda: bool(self._buf) or self._eof or self._closed, timeout)

    def take(self, max_bytes: int) -> bytes | None:
        """Take output that waits, with no wait.

        It returns b"" after close, and None when the output ended and
        there is nothing to take.
        """
        with self._cond:
            if self._closed:
                return b""
            if not self._buf:
                return None
            data = self._buf.popleft()
            if len(data) > max_bytes:
                self._buf.appendleft(data[max_bytes:])
                data = data[:max_bytes]
            self._waiting -= len(data)
            self._read_any = True
            self._cond.notify_all()
            return data

    def read(self, max_bytes: int, timeout: float | None) -> bytes:
        if not self.wait_readable(timeout):
            raise httpcore2.ReadTimeout("the daemon did not answer within the time limit")
        data = self.take(max_bytes)
        if data is not None:
            return data
        # The output ended before close.
        with self._cond:
            early = not self._read_any
        err = self.exit_error(early)
        if err is not None:
            raise err
        return b""

    def write(self, data: bytes, timeout: float | None) -> None:
        view = memoryview(data)
        deadline = None if timeout is None else time.monotonic() + timeout
        with self._write_lock:
            while view:
                if self._closed:
                    raise httpcore2.WriteError("the connection is closed")
                try:
                    n = os.write(self._stdin_fd, view)
                except BlockingIOError:
                    self._wait_writable(deadline)
                    continue
                except OSError as err:
                    if self._closed:
                        raise httpcore2.WriteError(err) from err
                    ssh_err = self.exit_error(True)
                    if ssh_err is not None:
                        raise ssh_err from None
                    raise httpcore2.WriteError(err) from err
                view = view[n:]

    def _wait_writable(self, deadline: float | None) -> None:
        # Wait until the pipe to ssh takes more bytes. poll works for each
        # file descriptor (select does not above FD_SETSIZE). The wait
        # stops each 0.1 seconds to check for a close. On Windows, the pipe
        # blocks, and a write never waits here.
        if sys.platform == "win32":
            return
        p = select.poll()
        p.register(self._stdin_fd, select.POLLOUT)
        while True:
            if self._closed:
                raise httpcore2.WriteError("the connection is closed")
            left = 0.1
            if deadline is not None:
                left = min(left, deadline - time.monotonic())
                if left <= 0:
                    raise httpcore2.WriteTimeout("the request to the daemon did not finish within the time limit")
            if p.poll(int(left * 1000) + 1):
                return

    def exit_error(self, early: bool) -> UnreachableError | None:
        """Wait a short time for ssh to exit, and return its error.

        It returns the error when early is True (the connection broke
        before the daemon answered) or when ssh exited with 255, and None
        for a normal end.
        """
        if not self._exited.wait(SSH_EXIT_WAIT):
            if not early:
                return None
            return self._error(-1)
        code = self._proc.returncode
        if code is None or code < 0:
            code = -1
        if not early and code != 255:
            return None
        return self._error(code)

    def _error(self, code: int) -> UnreachableError:
        if code >= 0:
            # ssh exited: wait for the last lines of its stderr. A child of
            # ssh can keep the pipe open, so the wait has a limit.
            self._stderr_done.wait(SSH_EXIT_WAIT)
        with self._cond:
            text = bytes(self._stderr).decode("utf-8", "replace")
        ssh_err = SSHError(code, clean_lines(text, SSH_STDERR_TAIL))
        err = UnreachableError(self._display, ssh_err)
        err.__cause__ = ssh_err
        return err

    def close(self) -> None:
        """Close the pipes. ssh then gets the end of its input and exits.

        If ssh does not exit within 2 seconds, close stops it, and on Unix
        also the other processes of its process group. close does not wait.
        """
        with self._cond:
            if self._closed:
                return
            self._closed = True
            self._cond.notify_all()
        # Close stdin only while no write runs: a write in another thread
        # must not use the number of the closed pipe, because the system
        # can give that number to a new file. A write that waits sees the
        # close within 0.1 seconds and stops. If a write runs now, the stop
        # thread closes stdin after it.
        stdin_closed = self._write_lock.acquire(blocking=False)
        if stdin_closed:
            try:
                self._close_stdin()
            finally:
                self._write_lock.release()

        def stop() -> None:
            if not stdin_closed:
                if not self._write_lock.acquire(timeout=SSH_EXIT_WAIT):
                    # A write still waits for ssh (a blocking pipe on
                    # Windows): stop ssh, so that the write fails.
                    _kill(self._proc)
                    self._write_lock.acquire()
                try:
                    self._close_stdin()
                finally:
                    self._write_lock.release()
            if not self._exited.wait(SSH_EXIT_WAIT):
                _kill(self._proc)

        threading.Thread(target=stop, name="sandpit-ssh-stop", daemon=True).start()

    def _close_stdin(self) -> None:
        # The caller holds the write lock.
        with contextlib.suppress(OSError):
            self._stdin.close()


class SSHStream(httpcore2.NetworkStream):
    """A connection to the daemon over the stdin and the stdout of one ssh process.

    When the output of ssh ends before the daemon sent a byte, or when ssh
    exits with 255, a read raises an UnreachableError whose ``__cause__``
    is an SSHError.
    """

    def __init__(self, proc: _SSHProcess) -> None:
        self._proc = proc

    def read(self, max_bytes: int, timeout: float | None = None) -> bytes:
        return self._proc.read(max_bytes, timeout)

    def write(self, buffer: bytes, timeout: float | None = None) -> None:
        if buffer:
            self._proc.write(buffer, timeout)

    def close(self) -> None:
        self._proc.close()

    def get_extra_info(self, info: str) -> Any:
        if info == "is_readable":
            # True when a read would not wait: the daemon sent data or ssh
            # closed its output. httpcore2 then does not use the idle
            # connection again.
            return self._proc.readable()
        if info == "sandpit.abort":
            return self._proc.close
        return None


class AsyncSSHStream(httpcore2.AsyncNetworkStream):
    """The async form of SSHStream. A worker thread waits for the output of ssh."""

    def __init__(self, proc: _SSHProcess) -> None:
        self._proc = proc

    async def read(self, max_bytes: int, timeout: float | None = None) -> bytes:
        if not self._proc.readable():
            # The wait takes no bytes, so a cancel loses no data.
            ok = await anyio.to_thread.run_sync(self._proc.wait_readable, timeout, abandon_on_cancel=True)
            if not ok:
                raise httpcore2.ReadTimeout("the daemon did not answer within the time limit")
        data = self._proc.take(max_bytes)
        if data is not None:
            return data
        # The end of the output waits for the exit of ssh, so it runs in a
        # worker thread.
        return await anyio.to_thread.run_sync(self._proc.read, max_bytes, 0)

    async def write(self, buffer: bytes, timeout: float | None = None) -> None:
        if buffer:
            await anyio.to_thread.run_sync(self._proc.write, buffer, timeout)

    async def aclose(self) -> None:
        self._proc.close()

    def get_extra_info(self, info: str) -> Any:
        if info == "is_readable":
            return self._proc.readable()
        if info == "sandpit.abort":
            return self._proc.close
        return None


class _Slots:
    # The slots of the ssh processes of one client: one slot for each ssh
    # process that runs, so that at most MAX_SSH_CONNECTIONS run. A slot is
    # free again when its process has exited, not when the connection
    # closes.

    def __init__(self) -> None:
        self._sem = threading.BoundedSemaphore(MAX_SSH_CONNECTIONS)

    def acquire(self, timeout: float) -> bool:
        return self._sem.acquire(timeout=timeout)

    def try_acquire(self) -> bool:
        return self._sem.acquire(blocking=False)

    def release(self) -> None:
        self._sem.release()


def _in_use(display: str) -> UnreachableError:
    return UnreachableError(display, f"all {MAX_SSH_CONNECTIONS} ssh connections of the client are in use")


class SSHDialer:
    """Start the ssh processes of one client: at most MAX_SSH_CONNECTIONS at a time."""

    def __init__(self, host: DaemonHost, command: str = DEFAULT_SSH_COMMAND) -> None:
        check_ssh_command(command)
        self._command = command
        self._args = dial_stdio_args(host)
        self._display = format_host(host)
        self._slots = _Slots()

    @property
    def args(self) -> list[str]:
        """The arguments of ssh, with no program name."""
        return list(self._args)

    def _start(self) -> _SSHProcess:
        released = threading.Event()

        def done() -> None:
            if not released.is_set():
                released.set()
                self._slots.release()

        try:
            return _SSHProcess(self._command, self._args, self._display, done)
        except OSError as err:
            done()
            text = err.strerror or type(err).__name__
            unreachable = UnreachableError(self._display, f"cannot start the ssh program: {text.lower()}")
            unreachable._cause = err
            raise unreachable from err
        except BaseException:
            done()
            raise

    def dial(self) -> SSHStream:
        """Start one ssh process and return a connection over it."""
        if not self._slots.acquire(SSH_SLOT_WAIT):
            raise _in_use(self._display)
        return SSHStream(self._start())

    async def dial_async(self) -> AsyncSSHStream:
        """The async form of dial."""
        deadline = time.monotonic() + SSH_SLOT_WAIT
        while not self._slots.try_acquire():
            if time.monotonic() >= deadline:
                raise _in_use(self._display)
            await anyio.sleep(0.05)
        # Popen can wait for the exec of the program, so it runs in a
        # worker thread. _start frees the slot when it fails. A cancel
        # comes after the thread ends: then close the new process.
        started: list[_SSHProcess] = []
        try:
            await anyio.to_thread.run_sync(lambda: started.append(self._start()))
        except BaseException:
            for proc in started:
                proc.close()
            raise
        return AsyncSSHStream(started[0])
