"""Copy files between the host and a sandbox, and extract tar streams safely.

Client.copy_from returns a tar stream of a path in a sandbox, and
Client.copy_to sends a tar stream to a sandbox. Client.stat returns the tar
header of a path, with no file data.

The stream of copy_from comes from the guest, so it is untrusted, and
nothing makes the guest keep to one top entry. Write it to the host only
with extract_tar, and set rename to the expected top name. The rules of
extract_tar are the rules of ExtractTar in the Go SDK (pkg/client).
"""

from __future__ import annotations

import contextlib
import copy
import errno
import io
import ntpath
import os
import posixpath
import stat
import sys
import tarfile
from collections.abc import AsyncIterable, Callable, Iterable, Iterator
from typing import IO, Any, Final

import anyio
import anyio.from_thread
import anyio.to_thread

from ._generated.api.files import get_files as _get_files
from ._generated.api.files import put_files as _put_files
from ._generated.types import UNSET, File
from .errors import TarStreamError, UnsafeEntryError
from .text import clean_text, go_quote

__all__ = [
    "DEFAULT_MAX_BYTES",
    "DEFAULT_MAX_ENTRIES",
    "MAX_TAR_HEADER",
    "check_windows_name",
    "extract_tar",
    "extract_tar_async",
    "first_header",
    "first_header_async",
]

DEFAULT_MAX_BYTES: Final = 64 << 30
"""The most file data that extract_tar writes by default, in bytes (64 GiB)."""

DEFAULT_MAX_ENTRIES: Final = 1 << 20
"""The most entries that extract_tar reads by default."""

MAX_TAR_HEADER: Final = 1 << 20
"""The largest PAX header or GNU long name of a tar stream, in bytes (1 MiB)."""

# The longest entry name or link target, in bytes.
_MAX_NAME = 4096

# The longest name element on Windows, in UTF-16 code units.
_MAX_WINDOWS_NAME = 255

# The size of one read from the source and of one write to a file.
_CHUNK = 1 << 20

_WINDOWS = sys.platform == "win32"

# The device names of Windows. Windows opens the device for such a name in
# any folder, also with an extension.
_WINDOWS_DEVICES = frozenset(
    ["CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"]
    + [f"COM{c}" for c in "0123456789\u00b9\u00b2\u00b3"]
    + [f"LPT{c}" for c in "0123456789\u00b9\u00b2\u00b3"]
)

# The header types that tarfile reads as part of the next entry.
_SPECIAL_TYPES = frozenset(
    [tarfile.GNUTYPE_LONGNAME, tarfile.GNUTYPE_LONGLINK, tarfile.XHDTYPE, tarfile.XGLTYPE, tarfile.SOLARIS_XHDTYPE]
)

# The extra check of Python 3.11.4 and later.
_data_filter: Callable[[tarfile.TarInfo, str], tarfile.TarInfo] | None = getattr(tarfile, "data_filter", None)

# The Windows errors of a link that this process or the file system cannot
# make, and the reasons.
_WINDOWS_LINK_REFUSALS = {
    1314: "Windows lets a program make symbolic links only in Developer Mode or with the right to make "
    "symbolic links (SeCreateSymbolicLinkPrivilege)",  # ERROR_PRIVILEGE_NOT_HELD
    50: "the file system of the target folder cannot keep this link",  # ERROR_NOT_SUPPORTED
    1: "the file system of the target folder cannot keep this link",  # ERROR_INVALID_FUNCTION
    1142: "the file has too many hard links",  # ERROR_TOO_MANY_LINKS
}


def get_files_request(sandbox: str, path: str, follow_links: bool) -> dict[str, Any]:
    """Return the arguments of the request of Client.copy_from."""
    return _get_files._get_kwargs(sandbox, path=path, follow_links=True if follow_links else UNSET)


def put_files_request(sandbox: str, path: str) -> dict[str, Any]:
    """Return the arguments of the request of Client.copy_to, with no body."""
    kw = _put_files._get_kwargs(sandbox, body=File(payload=io.BytesIO()), path=path)
    kw.pop("content", None)
    return kw


# ---- Read a tar stream ----


# The most PAX headers and GNU long names before one entry. tarfile reads
# them recursively and keeps each one in memory until the entry: a stream
# has at most a few of them for each entry.
_MAX_SPECIAL_HEADERS = 8


class _HeaderTooLarge(Exception):
    pass


class _TooManyHeaders(Exception):
    pass


class _BadHeader(Exception):
    # A tar header that is not complete or not valid. tarfile reads it as
    # the end of the stream when it is not the first header; Go's
    # archive/tar gives an error.
    pass


# The tarfile errors for a header that is not complete or not valid. They
# are not in the type stubs of tarfile.
_BAD_HEADER_ERRORS: tuple[type[Exception], ...] = tuple(
    getattr(tarfile, name) for name in ("TruncatedHeaderError", "InvalidHeaderError")
)


class _Sparse(Exception):
    def __init__(self, name: str) -> None:
        super().__init__()
        self.name = name


class _NoGlobals(dict[str, str]):
    # The global PAX headers of a TarFile. tarfile keeps the records of
    # each global header and adds them to each later entry, so a stream of
    # many global headers would use memory and time with no limit. Go's
    # ExtractTar skips global headers, so this dict keeps no records.

    def __setitem__(self, key: str, value: str) -> None:
        pass


class _TarInfo(tarfile.TarInfo):
    # A TarInfo that refuses a PAX header or a GNU long name larger than
    # MAX_TAR_HEADER, before tarfile reads it into memory, refuses more
    # than _MAX_SPECIAL_HEADERS of them before one entry, ignores global
    # PAX headers, refuses a header that is not valid, and refuses sparse
    # files, whose maps tarfile reads with no limit.

    @classmethod
    def fromtarfile(cls, tf: Any) -> Any:
        try:
            return super().fromtarfile(tf)
        except _BAD_HEADER_ERRORS as err:
            if tf.offset == 0:
                # tarfile gives a ReadError for the first header.
                raise
            raise _BadHeader(str(err)) from None

    def _proc_member(self, tf: Any) -> Any:
        if type(tf.pax_headers) is not _NoGlobals:
            tf.pax_headers = _NoGlobals()
        if self.type == tarfile.GNUTYPE_SPARSE:
            raise _Sparse(self.name)
        if self.type not in _SPECIAL_TYPES:
            return super()._proc_member(tf)  # type: ignore[misc]
        if self.size > MAX_TAR_HEADER:
            raise _HeaderTooLarge()
        depth = getattr(tf, "_sandpit_headers", 0)
        if depth >= _MAX_SPECIAL_HEADERS:
            raise _TooManyHeaders()
        tf._sandpit_headers = depth + 1
        try:
            return super()._proc_member(tf)  # type: ignore[misc]
        finally:
            tf._sandpit_headers = depth

    def _proc_gnusparse_10(self, next_member: Any, pax_headers: Any, tf: Any) -> Any:
        raise _Sparse(next_member.name)


class _Reader(io.RawIOBase):
    # A binary file over a function that returns the next part of a
    # stream, or b"" at the end.

    def __init__(self, pull: Callable[[], bytes]) -> None:
        super().__init__()
        self._pull = pull
        self._buf = b""
        self._eof = False
        self.total = 0

    def readable(self) -> bool:
        return True

    def readinto(self, b: Any) -> int:
        while not self._buf and not self._eof:
            chunk = self._pull()
            if chunk:
                self._buf = bytes(chunk)
            else:
                self._eof = True
        n = min(len(b), len(self._buf))
        b[:n] = self._buf[:n]
        self._buf = self._buf[n:]
        self.total += n
        return n


def _puller(source: Any) -> Callable[[], bytes]:
    # Return a function that reads the next part of source, or b"" at the
    # end. source is bytes, a binary file, a ByteStream, or an iterable of
    # bytes.
    if isinstance(source, str):
        raise TypeError("the source must be bytes, a binary file or an iterable of bytes, not text")
    if isinstance(source, (bytes, bytearray, memoryview)):
        source = io.BytesIO(bytes(source))
    iter_bytes = getattr(source, "iter_bytes", None)
    if callable(iter_bytes):
        return _iter_puller(iter_bytes())
    read = getattr(source, "read", None)
    if callable(read):
        return lambda: bytes(read(_CHUNK))
    if isinstance(source, Iterable):
        return _iter_puller(iter(source))
    raise TypeError("the source must be bytes, a binary file or an iterable of bytes")


def _iter_puller(it: Iterator[Any]) -> Callable[[], bytes]:
    def pull() -> bytes:
        for chunk in it:
            if chunk:
                return bytes(chunk)
        return b""

    return pull


def _async_puller(source: AsyncIterable[Any]) -> Callable[[], bytes]:
    # Return a function for a worker thread that reads the next part of an
    # async iterable in the event loop.
    if not isinstance(source, AsyncIterable):
        raise TypeError("the source must be an async iterable of bytes")
    it = source.__aiter__()

    async def next_chunk() -> bytes:
        async for chunk in it:
            if chunk:
                return bytes(chunk)
        return b""

    return lambda: anyio.from_thread.run(next_chunk)


def _stream_error(err: BaseException) -> TarStreamError:
    if isinstance(err, _HeaderTooLarge):
        return TarStreamError(f"read the tar stream: a tar header is larger than {MAX_TAR_HEADER >> 20} MiB")
    if isinstance(err, (RecursionError, _TooManyHeaders)):
        return TarStreamError("read the tar stream: the stream has too many headers for one entry")
    if isinstance(err, _BadHeader):
        text = clean_text(str(err), 200) or "the header is not valid"
        return TarStreamError(f"read the tar stream: bad tar header: {text}")
    text = clean_text(str(err), 200) or "the stream is not a valid tar stream"
    return TarStreamError(f"read the tar stream: {text}")


# The errors of the tar reader. A source can raise other errors, for example
# a RequestError when the connection breaks: these go to the caller as they
# are.
_TAR_ERRORS = (
    tarfile.TarError,
    _HeaderTooLarge,
    _TooManyHeaders,
    _BadHeader,
    RecursionError,
    UnicodeError,
    EOFError,
)


class _Tar:
    # A tar stream that reads one entry at a time.

    def __init__(self, pull: Callable[[], bytes]) -> None:
        self._reader = _Reader(pull)
        self._tf: tarfile.TarFile | None = None
        self._empty = False
        try:
            self._tf = tarfile.open(fileobj=self._reader, mode="r|", tarinfo=_TarInfo)  # noqa: SIM115
        except _Sparse as err:
            raise UnsafeEntryError(err.name, "sparse files are not supported") from None
        except _TAR_ERRORS as err:
            if isinstance(err, tarfile.ReadError) and self._reader.total == 0:
                # An empty stream has no entries, as in Go.
                self._empty = True
                return
            raise _stream_error(err) from err

    def next(self) -> tarfile.TarInfo | None:
        if self._tf is None:
            return None
        try:
            member = self._tf.next()
        except _Sparse as err:
            raise UnsafeEntryError(err.name, "sparse files are not supported") from None
        except _TAR_ERRORS as err:
            raise _stream_error(err) from err
        # Older versions of tarfile keep each member of a stream.
        members = getattr(self._tf, "members", None)
        if isinstance(members, list):
            members.clear()
        return member

    def data(self, member: tarfile.TarInfo) -> IO[bytes]:
        assert self._tf is not None
        f = self._tf.extractfile(member)
        assert f is not None
        return f


def first_header(source: Any) -> tarfile.TarInfo | None:
    """Return the first header of a tar stream, or None for a stream with no entries.

    It skips PAX global headers, and it reads no file data. source is
    bytes, a binary file, a ByteStream, or an iterable of bytes. The
    header comes from the stream: when the stream comes from a sandbox,
    its name and its link target are untrusted.
    """
    return _Tar(_puller(source)).next()


async def first_header_async(source: AsyncIterable[Any]) -> tarfile.TarInfo | None:
    """The async form of first_header, for an async iterable of bytes. It reads in a worker thread."""
    pull = _async_puller(source)
    return await anyio.to_thread.run_sync(lambda: _Tar(pull).next())


# ---- Names ----


class _Bad(Exception):
    # A name or a link target that extract_tar refuses, with the reason.
    pass


def _byte_len(s: str) -> int:
    return len(s.encode("utf-8", "surrogateescape"))


def _is_local(name: str) -> bool:
    # The rule of Go's filepath.IsLocal after the checks of _clean_name: on
    # Windows, a name with a drive or a colon is not local. The rules of
    # Windows names refuse device names.
    if _WINDOWS:
        return ":" not in name and not ntpath.isabs(name)
    return True


def _check_rename(rename: str) -> None:
    if rename not in ("", ".") and (
        "/" in rename or "\\" in rename or "\x00" in rename or rename == ".." or not _is_local(rename)
    ):
        raise ValueError(f"bad rename {go_quote(rename)}: use one file name")


def _clean_name(name: str) -> str:
    # Check an archive name and return it as a clean slash path relative
    # to the archive root, or "." for the root itself.
    if name == "":
        raise _Bad("empty name")
    if _byte_len(name) > _MAX_NAME:
        raise _Bad("name is too long")
    if "\x00" in name:
        raise _Bad("name has a NUL byte")
    if name.startswith("/"):
        raise _Bad("absolute path")
    if _WINDOWS and "\\" in name:
        raise _Bad("name has a backslash")
    if ".." in name.split("/"):
        raise _Bad('name has a ".." element')
    c = posixpath.normpath(name)
    if c == ".":
        return "."
    if not _is_local(c):
        raise _Bad("name is not a local path")
    return c


def _quote_char(ch: str) -> str:
    # A character in the form of Go's %q verb for a rune.
    if ch == "\\":
        return "'\\\\'"
    if ch == "'":
        return "'\\''"
    if 0x20 <= ord(ch) < 0x7F:
        return f"'{ch}'"
    return "'" + go_quote(ch)[1:-1] + "'"


def _check_windows_elem(el: str) -> None:
    try:
        el.encode("utf-8")
    except UnicodeEncodeError:
        raise _Bad("a name is not valid UTF-8, so Windows cannot keep it") from None
    units = 0
    for ch in el:
        cp = ord(ch)
        if cp < 0x20 or cp == 0x7F:
            raise _Bad(f"the name {go_quote(el)} has a control character, which Windows does not allow")
        if ch == ":":
            raise _Bad(f"the name {go_quote(el)} has a colon, which names an alternate data stream on Windows")
        if ch in '<>"|?*\\':
            raise _Bad(f"the name {go_quote(el)} has the character {_quote_char(ch)}, which Windows does not allow")
        units += 2 if cp > 0xFFFF else 1
    if el[-1] in ". ":
        raise _Bad(f"the name {go_quote(el)} ends with a dot or a space, which Windows removes")
    base = el.split(".", 1)[0]
    if base.rstrip(" ").upper() in _WINDOWS_DEVICES:
        raise _Bad(f"the name {go_quote(el)} is a device name on Windows")
    if units > _MAX_WINDOWS_NAME:
        raise _Bad(f"the name {go_quote(el)} is longer than {_MAX_WINDOWS_NAME} characters, the limit of Windows")


def check_windows_name(name: str) -> str:
    """Check each element of the slash path name for the rules of Windows names.

    It returns "" for a name that Windows can keep, or else the reason.
    The elements "", "." and ".." are not checked. It refuses an element
    that:

    - is not valid UTF-8, because Windows would keep another name;
    - has a control character, or one of < > " | ? * \\;
    - has a colon, which names an alternate data stream on Windows;
    - ends with a dot or a space, because Windows removes them;
    - is a device name, such as CON, NUL, COM1 or LPT1, also with an
      extension ("nul.txt") or with spaces before the extension;
    - is longer than 255 UTF-16 code units.

    The rules are portable, so that the tests run on each system.
    extract_tar uses them only on Windows.
    """
    try:
        _check_windows_name(name)
    except _Bad as err:
        return str(err)
    return ""


def _check_windows_name(name: str) -> None:
    for el in name.split("/"):
        if el not in ("", ".", ".."):
            _check_windows_elem(el)


# ---- The target folder ----

_O_CLOEXEC = getattr(os, "O_CLOEXEC", 0)
_O_BINARY = getattr(os, "O_BINARY", 0)
_O_DIRECTORY = getattr(os, "O_DIRECTORY", 0)
_O_NOFOLLOW = getattr(os, "O_NOFOLLOW", 0)
_HAS_DIR_FD = (
    bool(_O_DIRECTORY and _O_NOFOLLOW)
    and all(f in os.supports_dir_fd for f in (os.open, os.stat, os.mkdir, os.unlink, os.symlink, os.link))
    and os.stat in os.supports_follow_symlinks
)
_DIR_FLAGS = os.O_RDONLY | _O_DIRECTORY | _O_NOFOLLOW | _O_CLOEXEC
_FILE_ATTRIBUTE_DIRECTORY = 0x10


def _missing(err: OSError) -> bool:
    # A path that does not exist, or a parent that is not a folder.
    return isinstance(err, (FileNotFoundError, NotADirectoryError)) or err.errno == errno.ELOOP


class _Root:
    # The target folder of extract_tar.
    #
    # With descriptors (Linux, macOS and the BSDs), each operation opens the
    # parent folders one by one from a descriptor of the target folder,
    # with O_NOFOLLOW, as Go's os.Root does. A parallel change of the
    # target folder then cannot move a write out of it. With no descriptors
    # (Windows), the operations use paths, and extract_tar checks each
    # parent before it writes.

    def __init__(self, dest: str, use_fd: bool) -> None:
        self.path = os.path.abspath(dest)
        self._fd: int | None = None
        if use_fd:
            self._fd = os.open(dest, os.O_RDONLY | _O_DIRECTORY | _O_CLOEXEC)
        elif not os.path.isdir(dest):
            raise NotADirectoryError(errno.ENOTDIR, "the target folder is not a folder", dest)

    def close(self) -> None:
        if self._fd is not None:
            os.close(self._fd)
            self._fd = None

    @contextlib.contextmanager
    def _at(self, rel: str) -> Iterator[tuple[int | None, str]]:
        # Yield the descriptor of the parent of rel and the last element,
        # or None and the full path.
        parts = rel.split("/")
        if self._fd is None:
            yield None, os.path.join(self.path, *parts)
            return
        fd = self._fd
        opened: list[int] = []
        try:
            for el in parts[:-1]:
                fd = os.open(el, _DIR_FLAGS, dir_fd=fd)
                opened.append(fd)
            yield fd, parts[-1]
        finally:
            for f in opened:
                os.close(f)

    def lstat(self, rel: str) -> os.stat_result | None:
        try:
            with self._at(rel) as (fd, name):
                return os.stat(name, dir_fd=fd, follow_symlinks=False)
        except OSError as err:
            if _missing(err):
                return None
            raise

    def mkdir(self, rel: str, mode: int) -> None:
        with self._at(rel) as (fd, name):
            os.mkdir(name, mode, dir_fd=fd)

    def remove(self, rel: str) -> None:
        with self._at(rel) as (fd, name), contextlib.suppress(FileNotFoundError):
            os.unlink(name, dir_fd=fd)

    def create(self, rel: str) -> int:
        flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | _O_NOFOLLOW | _O_CLOEXEC | _O_BINARY
        with self._at(rel) as (fd, name):
            return os.open(name, flags, 0o600, dir_fd=fd)

    def symlink(self, target: str, rel: str) -> None:
        with self._at(rel) as (fd, name):
            if fd is None and _WINDOWS:
                # "/" does not work in the target of a Windows link.
                os.symlink(target.replace("/", "\\"), name)
            else:
                os.symlink(target, name, dir_fd=fd)

    def link(self, src: str, dst: str) -> None:
        with self._at(src) as (sfd, sname), self._at(dst) as (dfd, dname):
            if sfd is None:
                os.link(sname, dname)
            else:
                os.link(sname, dname, src_dir_fd=sfd, dst_dir_fd=dfd, follow_symlinks=False)

    def set_dir(self, rel: str, perm: int, mtime: float | None) -> None:
        # Set the mode and the time of a folder, never through a link.
        with self._at(rel) as (fd, name):
            if fd is None or sys.platform == "win32":
                os.chmod(name, perm)
                if mtime is not None:
                    _set_times(name, mtime)
                return
            dfd = os.open(name, _DIR_FLAGS, dir_fd=fd)
            try:
                os.fchmod(dfd, perm)
                if mtime is not None:
                    _set_times(dfd, mtime)
            finally:
                os.close(dfd)

    def full(self, rel: str) -> str:
        return os.path.join(self.path, *rel.split("/"))


def _set_times(target: int | str, mtime: float) -> None:
    # A time that the system cannot keep is not an error, as in Go.
    with contextlib.suppress(OSError, OverflowError, ValueError):
        os.utime(target, (mtime, mtime))


def _filter_reason(err: tarfile.FilterError) -> str:
    # The reasons of tarfile.data_filter, with no name or link target.
    if isinstance(err, tarfile.AbsolutePathError):
        return "absolute path"
    if isinstance(err, tarfile.OutsideDestinationError):
        return "the entry points out of the target folder"
    if isinstance(err, tarfile.SpecialFileError):
        return "special files are not allowed"
    if isinstance(err, tarfile.AbsoluteLinkError):
        return "link target is an absolute path"
    if isinstance(err, tarfile.LinkOutsideDestinationError):
        return "link target points out of the target folder"
    return "tarfile.data_filter refused the entry"


class _Extractor:
    def __init__(
        self,
        root: _Root,
        rename: str,
        max_bytes: int,
        max_entries: int,
        on_refused: Callable[[UnsafeEntryError], Any] | None,
        windows: bool,
    ) -> None:
        self._root = root
        self._rename = rename
        self._max_bytes = DEFAULT_MAX_BYTES if max_bytes == 0 else max_bytes
        self._max_entries = DEFAULT_MAX_ENTRIES if max_entries == 0 else max_entries
        self._on_refused = on_refused
        self._windows = windows
        self._written = 0
        self._count = 0
        self._top = ""
        self._files: set[str] = set()  # regular files that this stream wrote
        self._links: set[str] = set()  # symbolic links that this stream made
        self._dirs: set[str] = set()  # folders that this stream made or used
        self._made: set[str] = set()  # folders that this stream made
        self._dir_meta: list[tuple[str, int, float | None]] = []
        self._folded: dict[str, str] = {}

    def run(self, tar: _Tar) -> None:
        while True:
            member = tar.next()
            if member is None:
                return
            self._count += 1
            if self._max_entries > 0 and self._count > self._max_entries:
                raise TarStreamError(f"the tar stream has more than {self._max_entries} entries")
            try:
                self._entry(tar, member)
            except UnsafeEntryError as err:
                if self._on_refused is None:
                    raise
                # on_refused raises to stop. When it returns, skip the entry.
                self._on_refused(err)

    def _target(self, name: str) -> str:
        # Map an archive name to a path in the target folder, with the
        # rename.
        c = _clean_name(name)
        if self._rename == "":
            return c
        if c == ".":
            raise _Bad("the stream has no top entry to rename")
        first, _, rest = c.partition("/")
        if self._top == "":
            self._top = first
        elif first != self._top:
            raise _Bad("the stream has more than one top entry")
        if self._rename == ".":
            return rest or "."
        return self._rename + "/" + rest if rest else self._rename

    def _entry(self, tar: _Tar, m: tarfile.TarInfo) -> None:
        try:
            rel = self._target(m.name)
            if self._windows and rel != ".":
                # Check the path that the entry writes, after the rename.
                _check_windows_name(rel)
                self._check_case(rel)
        except _Bad as err:
            raise UnsafeEntryError(m.name, str(err)) from None
        t = m.type
        if t == tarfile.DIRTYPE:
            self._dir(m, rel)
        elif t in (tarfile.REGTYPE, tarfile.AREGTYPE):
            if rel == ".":
                raise UnsafeEntryError(m.name, "a file cannot replace the target folder")
            self._file(tar, m, rel)
        elif t == tarfile.SYMTYPE:
            if rel == ".":
                raise UnsafeEntryError(m.name, "a link cannot replace the target folder")
            self._symlink(m, rel)
        elif t == tarfile.LNKTYPE:
            if rel == ".":
                raise UnsafeEntryError(m.name, "a link cannot replace the target folder")
            self._hardlink(m, rel)
        elif t in (tarfile.CHRTYPE, tarfile.BLKTYPE):
            raise UnsafeEntryError(m.name, "device files are not allowed")
        elif t == tarfile.FIFOTYPE:
            raise UnsafeEntryError(m.name, "FIFOs are not allowed")
        else:
            kind = _quote_char(t.decode("latin-1")) if len(t) == 1 else go_quote(t.decode("latin-1"))
            raise UnsafeEntryError(m.name, f"unsupported entry type {kind}")

    def _filter(self, m: tarfile.TarInfo, rel: str, link: str | None = None) -> None:
        # The extra check of tarfile.data_filter, on the names after the
        # rename. It runs after the checks of the parents and after the
        # removal of an old file or link at rel, so that it refuses only
        # what the rules of the SDK would let through.
        if _data_filter is None:
            return
        c = copy.copy(m)
        c.name = rel
        if link is not None:
            c.linkname = link
        try:
            _data_filter(c, self._root.path)
        except tarfile.FilterError as err:
            raise UnsafeEntryError(m.name, _filter_reason(err)) from None

    def _check_case(self, rel: str) -> None:
        # Refuse rel, or a folder of it, when it differs from an earlier
        # path of the stream only in case. Windows would write both to one
        # file or folder. casefold joins more names than Windows does, so
        # the rule can refuse more names than Windows needs, never fewer.
        p = ""
        for el in rel.split("/"):
            p = el if not p else p + "/" + el
            k = p.casefold()
            prev = self._folded.get(k)
            if prev is not None and prev != p:
                raise _Bad(
                    f"{go_quote(p)} differs from the earlier name {go_quote(prev)} only in case, "
                    "and Windows cannot keep both"
                )
            self._folded[k] = p

    def _parents(self, name: str, rel: str) -> None:
        # Make sure that each parent of rel is a real folder. Make the
        # parents that do not exist. Refuse a parent that is a link, so that
        # no write goes through a link.
        d = posixpath.dirname(rel)
        if d == "":
            return
        if d in self._dirs:
            # A folder that this stream made or checked. Check it again: a
            # later entry cannot replace a folder, but the target folder can
            # change in parallel.
            st = self._root.lstat(d)
            if st is not None and stat.S_ISDIR(st.st_mode):
                return
        p = ""
        for el in d.split("/"):
            p = el if not p else p + "/" + el
            st = self._root.lstat(p)
            if st is None:
                made = True
                try:
                    self._root.mkdir(p, 0o755)
                except FileExistsError:
                    made = False
                st = self._root.lstat(p)
                if st is None or not stat.S_ISDIR(st.st_mode):
                    raise UnsafeEntryError(name, f"parent {p} is not a folder")
                if made:
                    self._made.add(p)
            elif stat.S_ISLNK(st.st_mode):
                raise UnsafeEntryError(name, f"parent {p} is a symbolic link")
            elif not stat.S_ISDIR(st.st_mode):
                raise UnsafeEntryError(name, f"parent {p} is not a folder")
            self._dirs.add(p)

    def _clear(self, name: str, rel: str) -> None:
        # Remove a file or a link at rel, so that a new entry never writes
        # through a link or a hard link. Refuse to remove a folder.
        st = self._root.lstat(rel)
        if st is None:
            return
        if stat.S_ISDIR(st.st_mode):
            raise UnsafeEntryError(name, f"{rel} is a folder")
        self._root.remove(rel)
        self._files.discard(rel)
        self._links.discard(rel)

    def _dir(self, m: tarfile.TarInfo, rel: str) -> None:
        if rel == ".":
            # The target folder itself. Do not change it.
            return
        self._parents(m.name, rel)
        st = self._root.lstat(rel)
        if st is not None and not stat.S_ISDIR(st.st_mode):
            raise UnsafeEntryError(m.name, f"{rel} exists and is not a folder")
        self._filter(m, rel)
        if st is None:
            self._root.mkdir(rel, 0o700)
            self._made.add(rel)
        self._dirs.add(rel)
        # Set the mode and the time only of a folder that this stream made:
        # a stream must not change a folder of the host, for example make
        # ~/.ssh writable for all.
        if rel in self._made:
            self._dir_meta.append((rel, m.mode & 0o777, m.mtime))

    def _file(self, tar: _Tar, m: tarfile.TarInfo, rel: str) -> None:
        if m.size < 0:
            raise UnsafeEntryError(m.name, "bad size")
        if self._max_bytes > 0 and m.size > self._max_bytes - self._written:
            raise TarStreamError(f"the tar stream has more than {self._max_bytes} bytes of file data")
        self._parents(m.name, rel)
        self._clear(m.name, rel)
        self._filter(m, rel)
        fd = self._root.create(rel)
        try:
            src = tar.data(m)
            left = m.size
            while left > 0:
                try:
                    chunk = src.read(min(left, _CHUNK))
                except _TAR_ERRORS as err:
                    raise _stream_error(err) from err
                if not chunk:
                    break
                view = memoryview(chunk)
                while view:
                    n = os.write(fd, view)
                    view = view[n:]
                left -= len(chunk)
                self._written += len(chunk)
            if left:
                raise TarStreamError("read the tar stream: the stream ended in the middle of a file")
            if hasattr(os, "fchmod"):
                os.fchmod(fd, m.mode & 0o777)
            if os.utime in os.supports_fd:
                _set_times(fd, m.mtime)
        finally:
            os.close(fd)
        if not hasattr(os, "fchmod"):
            os.chmod(self._root.full(rel), m.mode & 0o777)
        if os.utime not in os.supports_fd:
            _set_times(self._root.full(rel), m.mtime)
        self._files.add(rel)

    def _check_link_target(self, rel: str, target: str) -> str:
        # Check the target of a symbolic link at rel, and return the clean
        # target. The target must be relative, and can have ".." elements
        # only at its start. With this form and real parent folders, the
        # link cannot resolve to a place out of the target folder.
        if target == "":
            raise _Bad("empty link target")
        if _byte_len(target) > _MAX_NAME:
            raise _Bad("link target is too long")
        if "\x00" in target:
            raise _Bad("link target has a NUL byte")
        if target.startswith("/") or os.path.isabs(target) or (_WINDOWS and ntpath.splitdrive(target)[0]):
            raise _Bad("link target is an absolute path")
        if _WINDOWS and "\\" in target:
            raise _Bad("link target has a backslash")
        # Check the raw elements, not the clean form: "a/x/../.." is clean
        # as ".", but the kernel resolves it through the link a/x.
        els = [el for el in target.split("/") if el not in ("", ".")]
        up = 0
        while up < len(els) and els[up] == "..":
            up += 1
        if ".." in els[up:]:
            raise _Bad('link target has ".." after a name')
        clean = posixpath.normpath(target)
        resolved = posixpath.normpath(posixpath.join(posixpath.dirname(rel), clean))
        if resolved == ".." or resolved.startswith("../") or resolved.startswith("/"):
            raise _Bad("link target points out of the target folder")
        # A link that this stream did not make can point anywhere. Refuse a
        # target that goes through such a link.
        p = ""
        for el in resolved.split("/"):
            if el == ".":
                continue
            p = el if not p else p + "/" + el
            st = self._root.lstat(p)
            if st is None:
                break
            if stat.S_ISLNK(st.st_mode) and p not in self._links:
                raise _Bad(f"link target goes through {p}, a link that is not in the stream")
            if not stat.S_ISDIR(st.st_mode):
                break
        return clean

    def _link_error(self, name: str, err: OSError) -> None:
        reason = _WINDOWS_LINK_REFUSALS.get(getattr(err, "winerror", None) or -1) if self._windows else None
        if reason is not None:
            raise UnsafeEntryError(name, reason) from None
        raise err

    def _symlink(self, m: tarfile.TarInfo, rel: str) -> None:
        try:
            target = self._check_link_target(rel, m.linkname)
        except _Bad as err:
            raise UnsafeEntryError(m.name, str(err)) from None
        if self._windows and check_windows_name(target):
            # The reason does not give the target: an error never holds the
            # text of a link target.
            raise UnsafeEntryError(
                m.name,
                "the link target has a name that Windows cannot keep, for example a device name, "
                "a name with a colon or another character that Windows does not allow, "
                "or a name that ends with a dot or a space",
            )
        self._parents(m.name, rel)
        self._clear(m.name, rel)
        self._filter(m, rel)
        try:
            self._root.symlink(target, rel)
        except OSError as err:
            self._link_error(m.name, err)
        self._links.add(rel)

    def _hardlink(self, m: tarfile.TarInfo, rel: str) -> None:
        if _byte_len(m.linkname) > _MAX_NAME:
            raise UnsafeEntryError(m.name, "link target is too long")
        try:
            target = self._target(m.linkname)
        except _Bad as err:
            raise UnsafeEntryError(m.name, f"hard link target: {err}") from None
        if target == rel:
            raise UnsafeEntryError(m.name, "hard link to itself")
        if target not in self._files:
            raise UnsafeEntryError(m.name, f"hard link target {target} is not a file of this stream")
        st = self._root.lstat(target)
        if st is None or not stat.S_ISREG(st.st_mode):
            raise UnsafeEntryError(m.name, f"hard link target {target} is not a regular file")
        self._parents(m.name, rel)
        self._clear(m.name, rel)
        self._filter(m, rel, target)
        try:
            self._root.link(target, rel)
        except OSError as err:
            self._link_error(m.name, err)
        self._files.add(rel)

    def finish(self) -> None:
        # Make the folder links of Windows, then set the folder modes and
        # times, deepest first, after all entries are written.
        if self._windows and _WINDOWS:
            self._fix_dir_links()
        for rel, perm, mtime in reversed(self._dir_meta):
            st = self._root.lstat(rel)
            if st is None or not stat.S_ISDIR(st.st_mode):
                continue
            self._root.set_dir(rel, perm, mtime)

    def _fix_dir_links(self) -> None:
        # Windows makes a link as a file link when its target is not there
        # yet, for example a folder that comes later in the stream. A file
        # link to a folder does not work: make it a folder link.
        for rel in sorted(self._links):
            st = self._root.lstat(rel)
            if st is None or not stat.S_ISLNK(st.st_mode):
                continue
            if getattr(st, "st_file_attributes", _FILE_ATTRIBUTE_DIRECTORY) & _FILE_ATTRIBUTE_DIRECTORY:
                continue
            path = self._root.full(rel)
            try:
                is_dir = stat.S_ISDIR(os.stat(path).st_mode)
            except OSError:
                continue
            if not is_dir:
                continue
            target = os.readlink(path)
            os.unlink(path)
            os.symlink(target, path, target_is_directory=True)


def extract_tar(
    source: Any,
    dest: str | os.PathLike[str],
    *,
    rename: str = "",
    max_bytes: int = 0,
    max_entries: int = 0,
    on_refused: Callable[[UnsafeEntryError], Any] | None = None,
    _windows: bool | None = None,
) -> None:
    """Write a tar stream into the folder dest, which must exist.

    The stream is untrusted, for example a stream from a sandbox. source is
    bytes, a binary file, a ByteStream (from Client.copy_from), or an
    iterable of bytes. extract_tar:

    - refuses absolute names, names with "..", and names with a NUL byte;
    - refuses symbolic links with an absolute target, or a target that
      points out of dest; a target can have ".." only at its start;
    - refuses hard links to anything but a regular file of the same stream;
    - refuses writes through a symbolic link: each parent of an entry must
      be a real folder;
    - refuses device files, FIFOs, sparse files and unknown entry types;
    - removes setuid, setgid and sticky bits, and does not change owners;
    - replaces a file or a link that exists, but never a folder with a
      file, or a file with a folder;
    - does not set the mode or the times of a folder that exists before
      the stream;
    - stops at the size limits.

    On Windows, it also refuses names that Windows cannot keep (see
    check_windows_name), a name that differs from an earlier name of the
    stream only in case, and a link that this process or the file system
    cannot make, for example a symbolic link with no Developer Mode.

    rename replaces the first element of each entry name. "." puts the
    contents of the top folder directly in dest. With rename set, all
    entries must have the same first element, so the stream can write only
    one name in dest. With an empty rename, the stream can write any name
    in dest, for example .bashrc next to the folder that you expect. For a
    stream from a sandbox, set rename to the expected top name: the base
    name of the path of copy_from, or "." for its contents.

    max_bytes limits the file data (0: 64 GiB; below 0: no limit), and
    max_entries the number of entries (0: 1048576; below 0: no limit). A
    stream over a limit raises a TarStreamError.

    on_refused, if set, is called with the UnsafeEntryError of each entry
    that extract_tar refuses. When it returns, extract_tar skips the entry
    and goes on. To stop, raise an error in on_refused. With no
    on_refused, extract_tar raises the UnsafeEntryError of the first
    refused entry.

    On Linux, macOS and the BSDs, extract_tar does all file operations
    through a descriptor of dest and opens each parent folder with
    O_NOFOLLOW, so that a parallel change of dest cannot move a write out
    of dest. On Windows, it uses paths. On Python 3.11.4 or later, it
    also checks each entry with tarfile.data_filter. An error of the
    source, for example a RequestError when the connection breaks, goes
    to the caller as it is. Entries written before an error stay in dest.
    """
    _check_rename(rename)
    windows = _WINDOWS if _windows is None else _windows
    pull = _puller(source)
    root = _Root(os.fspath(dest), _HAS_DIR_FD)
    try:
        x = _Extractor(root, rename, max_bytes, max_entries, on_refused, windows)
        x.run(_Tar(pull))
        x.finish()
    finally:
        root.close()


async def extract_tar_async(
    source: AsyncIterable[Any],
    dest: str | os.PathLike[str],
    *,
    rename: str = "",
    max_bytes: int = 0,
    max_entries: int = 0,
    on_refused: Callable[[UnsafeEntryError], Any] | None = None,
) -> None:
    """The async form of extract_tar, for an async iterable of bytes, for example an AsyncByteStream.

    The extract runs in a worker thread, and on_refused is called in that
    thread. See extract_tar for the rules.
    """
    _check_rename(rename)
    pull = _async_puller(source)
    await anyio.to_thread.run_sync(
        lambda: extract_tar(
            _PullSource(pull),
            dest,
            rename=rename,
            max_bytes=max_bytes,
            max_entries=max_entries,
            on_refused=on_refused,
        )
    )


class _PullSource:
    # A source of extract_tar over a pull function.

    def __init__(self, pull: Callable[[], bytes]) -> None:
        self._pull = pull

    def read(self, _size: int) -> bytes:
        return self._pull()
