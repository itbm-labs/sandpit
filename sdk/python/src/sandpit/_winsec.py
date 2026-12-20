"""Read the access tokens of Windows processes, and open the named pipe of the daemon.

The rules are the rules of the Go packages internal/winsec and
internal/peercred. The process on the named pipe of the daemon must have
the user SID of this process and all the access of that user: its token is
not restricted, it is not an AppContainer token, and its integrity level is
Medium or higher. So a jailed process of the same user cannot act as the
daemon.

This module works only on Windows.
"""

from __future__ import annotations

import sys
import time

from .errors import ForeignDaemonError, SDKError, UnreachableError

# The mandatory integrity level Medium.
INTEGRITY_MEDIUM = 0x2000

if sys.platform == "win32":
    import ctypes
    import msvcrt
    import os
    from ctypes import wintypes

    _advapi32 = ctypes.WinDLL("advapi32", use_last_error=True)
    _kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)

    _TOKEN_QUERY = 0x0008
    _PROCESS_QUERY_LIMITED_INFORMATION = 0x1000
    _TOKEN_USER = 1
    _TOKEN_INTEGRITY_LEVEL = 25
    _TOKEN_IS_APP_CONTAINER = 29
    _GENERIC_READ = 0x80000000
    _GENERIC_WRITE = 0x40000000
    _OPEN_EXISTING = 3
    # SECURITY_SQOS_PRESENT with SECURITY_ANONYMOUS: the server of the pipe
    # cannot act as this user.
    _SECURITY_SQOS_PRESENT = 0x00100000
    _SECURITY_ANONYMOUS = 0
    _ERROR_PIPE_BUSY = 231
    _ERROR_FILE_NOT_FOUND = 2
    _INVALID_HANDLE_VALUE = wintypes.HANDLE(-1).value

    class _SIDAndAttributes(ctypes.Structure):
        _fields_ = [("Sid", ctypes.c_void_p), ("Attributes", wintypes.DWORD)]

    _advapi32.OpenProcessToken.argtypes = [wintypes.HANDLE, wintypes.DWORD, ctypes.POINTER(wintypes.HANDLE)]
    _advapi32.OpenProcessToken.restype = wintypes.BOOL
    _advapi32.GetTokenInformation.argtypes = [
        wintypes.HANDLE,
        ctypes.c_int,
        ctypes.c_void_p,
        wintypes.DWORD,
        ctypes.POINTER(wintypes.DWORD),
    ]
    _advapi32.GetTokenInformation.restype = wintypes.BOOL
    _advapi32.ConvertSidToStringSidW.argtypes = [ctypes.c_void_p, ctypes.POINTER(wintypes.LPWSTR)]
    _advapi32.ConvertSidToStringSidW.restype = wintypes.BOOL
    _advapi32.IsTokenRestricted.argtypes = [wintypes.HANDLE]
    _advapi32.IsTokenRestricted.restype = wintypes.BOOL
    _advapi32.GetSidSubAuthorityCount.argtypes = [ctypes.c_void_p]
    _advapi32.GetSidSubAuthorityCount.restype = ctypes.POINTER(ctypes.c_ubyte)
    _advapi32.GetSidSubAuthority.argtypes = [ctypes.c_void_p, wintypes.DWORD]
    _advapi32.GetSidSubAuthority.restype = ctypes.POINTER(wintypes.DWORD)
    _kernel32.GetCurrentProcess.argtypes = []
    _kernel32.GetCurrentProcess.restype = wintypes.HANDLE
    _kernel32.OpenProcess.argtypes = [wintypes.DWORD, wintypes.BOOL, wintypes.DWORD]
    _kernel32.OpenProcess.restype = wintypes.HANDLE
    _kernel32.CloseHandle.argtypes = [wintypes.HANDLE]
    _kernel32.CloseHandle.restype = wintypes.BOOL
    _kernel32.LocalFree.argtypes = [ctypes.c_void_p]
    _kernel32.LocalFree.restype = ctypes.c_void_p
    _kernel32.GetNamedPipeServerProcessId.argtypes = [wintypes.HANDLE, ctypes.POINTER(wintypes.ULONG)]
    _kernel32.GetNamedPipeServerProcessId.restype = wintypes.BOOL
    _kernel32.CreateFileW.argtypes = [
        wintypes.LPCWSTR,
        wintypes.DWORD,
        wintypes.DWORD,
        ctypes.c_void_p,
        wintypes.DWORD,
        wintypes.DWORD,
        wintypes.HANDLE,
    ]
    _kernel32.CreateFileW.restype = wintypes.HANDLE
    _kernel32.WaitNamedPipeW.argtypes = [wintypes.LPCWSTR, wintypes.DWORD]
    _kernel32.WaitNamedPipeW.restype = wintypes.BOOL

    def _last_error() -> OSError:
        code = ctypes.get_last_error()
        return OSError(0, ctypes.FormatError(code).strip(), None, code)

    def _token_information(token: int, cls: int) -> ctypes.Array[ctypes.c_char]:
        size = wintypes.DWORD(0)
        _advapi32.GetTokenInformation(token, cls, None, 0, ctypes.byref(size))
        if size.value == 0:
            raise _last_error()
        buf = ctypes.create_string_buffer(size.value)
        if not _advapi32.GetTokenInformation(token, cls, buf, size, ctypes.byref(size)):
            raise _last_error()
        return buf

    def _sid_string(sid: int | None) -> str:
        text = wintypes.LPWSTR()
        if not _advapi32.ConvertSidToStringSidW(sid, ctypes.byref(text)):
            raise _last_error()
        try:
            return text.value or ""
        finally:
            _kernel32.LocalFree(ctypes.cast(text, ctypes.c_void_p))

    def _token_user_sid(token: int) -> str:
        buf = _token_information(token, _TOKEN_USER)
        user = _SIDAndAttributes.from_buffer(buf)
        return _sid_string(user.Sid)

    def _open_token(process: int) -> int:
        token = wintypes.HANDLE()
        if not _advapi32.OpenProcessToken(process, _TOKEN_QUERY, ctypes.byref(token)):
            raise _last_error()
        return token.value or 0

    def current_user_sid() -> str:
        """Return the user SID of this process."""
        token = _open_token(_kernel32.GetCurrentProcess())
        try:
            return _token_user_sid(token)
        finally:
            _kernel32.CloseHandle(token)

    def _check_pipe_server(handle: int) -> None:
        # Read the access token of the process on the named pipe and check
        # it (winsec.Info.CheckSameUser).
        pid = wintypes.ULONG(0)
        if not _kernel32.GetNamedPipeServerProcessId(handle, ctypes.byref(pid)):
            raise _last_error()
        process = _kernel32.OpenProcess(_PROCESS_QUERY_LIMITED_INFORMATION, False, pid.value)
        if not process:
            raise _last_error()
        try:
            token = _open_token(process)
        finally:
            _kernel32.CloseHandle(process)
        try:
            sid = _token_user_sid(token)
            restricted = bool(_advapi32.IsTokenRestricted(token))
            app = _token_information(token, _TOKEN_IS_APP_CONTAINER)
            app_container = int.from_bytes(bytes(app)[:4], "little") != 0
            label = _SIDAndAttributes.from_buffer(_token_information(token, _TOKEN_INTEGRITY_LEVEL))
            count = _advapi32.GetSidSubAuthorityCount(label.Sid)[0]
            integrity = _advapi32.GetSidSubAuthority(label.Sid, count - 1)[0] if count > 0 else 0
        finally:
            _kernel32.CloseHandle(token)
        own = current_user_sid()
        reason = ""
        if sid != own:
            reason = "belongs to another user"
        elif restricted:
            reason = "has a restricted token"
        elif app_container:
            reason = "runs in an AppContainer"
        elif integrity < INTEGRITY_MEDIUM:
            reason = f"has an integrity level (0x{integrity:04x}) below Medium"
        if reason:
            raise ForeignDaemonError(-1, pid.value, sid=sid, reason=reason)

    class PipeStream:
        """A connection to the named pipe of the daemon, with blocking reads and writes."""

        def __init__(self, handle: int) -> None:
            fd = msvcrt.open_osfhandle(handle, os.O_RDWR | getattr(os, "O_BINARY", 0))
            self._file = open(fd, "r+b", buffering=0)  # noqa: SIM115

        def read(self, max_bytes: int) -> bytes:
            data = self._file.read(max_bytes)
            return data or b""

        def write(self, data: bytes) -> None:
            view = memoryview(data)
            while view:
                n = self._file.write(view)
                if not n:
                    raise OSError("the named pipe accepts no more data")
                view = view[n:]

        def close(self) -> None:
            self._file.close()

    def open_daemon_pipe(name: str, timeout: float | None) -> PipeStream:
        """Open the named pipe of the daemon and check the process on it."""
        deadline = None if timeout is None else time.monotonic() + timeout
        while True:
            handle = _kernel32.CreateFileW(
                name,
                _GENERIC_READ | _GENERIC_WRITE,
                0,
                None,
                _OPEN_EXISTING,
                _SECURITY_SQOS_PRESENT | _SECURITY_ANONYMOUS,
                None,
            )
            if handle and handle != _INVALID_HANDLE_VALUE:
                break
            err = _last_error()
            if err.winerror == _ERROR_FILE_NOT_FOUND:
                raise UnreachableError(name, "the named pipe does not exist")
            if err.winerror != _ERROR_PIPE_BUSY:
                raise UnreachableError(name, err)
            left = 5.0 if deadline is None else deadline - time.monotonic()
            if left <= 0:
                raise UnreachableError(name, "the named pipe is busy")
            _kernel32.WaitNamedPipeW(name, max(1, int(left * 1000)))
        try:
            _check_pipe_server(handle)
        except ForeignDaemonError:
            _kernel32.CloseHandle(handle)
            raise
        except OSError as err:
            _kernel32.CloseHandle(handle)
            raise SDKError(f"check the owner of the daemon pipe: {err.strerror or err}") from err
        return PipeStream(handle)
