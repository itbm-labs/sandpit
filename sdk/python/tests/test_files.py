"""Tests of the file copy: extract_tar, first_header, and the copy calls on the fake daemon."""

from __future__ import annotations

import contextlib
import io
import os
import stat
import sys
import tarfile
import tempfile
from collections.abc import AsyncIterator, Iterator
from pathlib import Path
from typing import Any

import anyio
import pytest
from hypothesis import given, settings
from hypothesis import strategies as st

from conftest import Fake
from sandpit_sdk import (
    AsyncClient,
    Client,
    RequestError,
    SandpitError,
    TarStreamError,
    UnsafeEntryError,
    check_windows_name,
    extract_tar,
    extract_tar_async,
    first_header,
)

pytestmark = pytest.mark.anyio

posix_only = pytest.mark.skipif(sys.platform == "win32", reason="the test makes symbolic links and POSIX modes")

MTIME = 1_700_000_000

Entry = tuple[tarfile.TarInfo, bytes]


def reg(name: str, data: bytes = b"", mode: int = 0o644) -> Entry:
    ti = tarfile.TarInfo(name)
    ti.size = len(data)
    ti.mode = mode
    ti.mtime = MTIME
    return ti, data


def folder(name: str, mode: int = 0o755) -> Entry:
    ti = tarfile.TarInfo(name)
    ti.type = tarfile.DIRTYPE
    ti.mode = mode
    ti.mtime = MTIME
    return ti, b""


def link(name: str, target: str, kind: bytes = tarfile.SYMTYPE) -> Entry:
    ti = tarfile.TarInfo(name)
    ti.type = kind
    ti.linkname = target
    ti.mtime = MTIME
    return ti, b""


def special(name: str, kind: bytes) -> Entry:
    ti = tarfile.TarInfo(name)
    ti.type = kind
    return ti, b""


def tar_of(*entries: Entry, fmt: int = tarfile.PAX_FORMAT, **kw: Any) -> bytes:
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w", format=fmt, **kw) as tf:
        for ti, data in entries:
            tf.addfile(ti, io.BytesIO(data) if data else None)
    return buf.getvalue()


def refused(source: bytes, dest: Path, **kw: Any) -> UnsafeEntryError:
    with pytest.raises(UnsafeEntryError) as info:
        extract_tar(source, dest, **kw)
    return info.value


@posix_only
def test_extract(tmp_path: Path) -> None:
    data = tar_of(
        folder("top", 0o750),
        reg("top/a.txt", b"hello", 0o4755),
        folder("top/sub"),
        reg("top/sub/b.txt", b"b"),
        link("top/l", "a.txt"),
        link("top/sub/up", "../a.txt"),
        link("top/h", "top/a.txt", tarfile.LNKTYPE),
    )
    extract_tar(data, tmp_path)
    top = tmp_path / "top"
    assert (top / "a.txt").read_bytes() == b"hello"
    # The setuid bit is removed.
    assert stat.S_IMODE((top / "a.txt").stat().st_mode) == 0o755
    assert (top / "a.txt").stat().st_mtime == MTIME
    assert os.readlink(top / "l") == "a.txt"
    assert (top / "sub" / "up").read_bytes() == b"hello"
    assert (top / "h").stat().st_ino == (top / "a.txt").stat().st_ino
    # A folder that the stream made gets the mode and the time of its entry.
    assert stat.S_IMODE(top.stat().st_mode) == 0o750
    assert top.stat().st_mtime == MTIME


@posix_only
def test_source_kinds(tmp_path: Path) -> None:
    data = tar_of(reg("f", b"x" * 3000))

    def chunks() -> Iterator[bytes]:
        for i in range(0, len(data), 7):
            yield data[i : i + 7]
        yield b""

    for i, source in enumerate([data, bytearray(data), io.BytesIO(data), chunks(), [data]]):
        d = tmp_path / str(i)
        d.mkdir()
        extract_tar(source, d)
        assert (d / "f").read_bytes() == b"x" * 3000
    with pytest.raises(TypeError, match="not text"):
        extract_tar("text", tmp_path)
    with pytest.raises(TypeError):
        extract_tar(42, tmp_path)


def test_empty_stream(tmp_path: Path) -> None:
    extract_tar(b"", tmp_path)
    assert list(tmp_path.iterdir()) == []
    assert first_header(b"") is None
    # Only the end blocks.
    assert first_header(tar_of()) is None


def test_target_folder_must_exist(tmp_path: Path) -> None:
    with pytest.raises(FileNotFoundError):
        extract_tar(tar_of(reg("f")), tmp_path / "nope")
    (tmp_path / "file").write_bytes(b"")
    with pytest.raises(NotADirectoryError):
        extract_tar(tar_of(reg("f")), tmp_path / "file")


@posix_only
def test_rename(tmp_path: Path) -> None:
    data = tar_of(folder("box"), reg("box/a", b"a"), reg("box/sub/b", b"b"))
    (tmp_path / "1").mkdir()
    extract_tar(data, tmp_path / "1", rename="new")
    assert (tmp_path / "1" / "new" / "a").read_bytes() == b"a"
    assert (tmp_path / "1" / "new" / "sub" / "b").read_bytes() == b"b"
    (tmp_path / "2").mkdir()
    extract_tar(data, tmp_path / "2", rename=".")
    assert sorted(p.name for p in (tmp_path / "2").iterdir()) == ["a", "sub"]
    # A hard link target gets the rename too.
    (tmp_path / "3").mkdir()
    extract_tar(tar_of(reg("x/f", b"f"), link("x/h", "x/f", tarfile.LNKTYPE)), tmp_path / "3", rename="y")
    assert (tmp_path / "3" / "y" / "h").read_bytes() == b"f"
    # With rename, the stream can write only one name in dest.
    (tmp_path / "4").mkdir()
    err = refused(tar_of(reg("box/a"), reg(".bashrc", b"evil")), tmp_path / "4", rename="box")
    assert err.name == ".bashrc"
    assert "more than one top entry" in err.reason
    assert not (tmp_path / "4" / ".bashrc").exists()
    err = refused(tar_of(folder(".")), tmp_path / "4", rename="box")
    assert "no top entry to rename" in err.reason
    for bad in ["a/b", "..", "a\\b", "a\x00b"]:
        with pytest.raises(ValueError, match="bad rename"):
            extract_tar(b"", tmp_path, rename=bad)


@pytest.mark.parametrize(
    ("entry", "reason"),
    [
        (reg("/etc/x"), "absolute path"),
        (reg("../x"), '".." element'),
        (reg("a/../../x"), '".." element'),
        (reg("a" * 4097), "name is too long"),
        (special("dev", tarfile.CHRTYPE), "device files are not allowed"),
        (special("blk", tarfile.BLKTYPE), "device files are not allowed"),
        (special("fifo", tarfile.FIFOTYPE), "FIFOs are not allowed"),
        (special("odd", b"Z"), "unsupported entry type 'Z'"),
        (link("l", "/etc/passwd"), "link target is an absolute path"),
        (link("l", "../x"), "link target points out of the target folder"),
        (link("a/l", "../../x"), "link target points out of the target folder"),
        (link("l", "a/../../x"), '".." after a name'),
        (link("l", ""), "empty link target"),
        (link("h", "/etc/passwd", tarfile.LNKTYPE), "hard link target: absolute path"),
        (link("h", "h", tarfile.LNKTYPE), "hard link to itself"),
        (link("h", "nope", tarfile.LNKTYPE), "hard link target nope is not a file of this stream"),
        (reg("."), "a file cannot replace the target folder"),
    ],
)
def test_unsafe_entries(tmp_path: Path, entry: Entry, reason: str) -> None:
    err = refused(tar_of(entry), tmp_path)
    assert reason in err.reason
    assert err.name == entry[0].name
    assert list(tmp_path.iterdir()) == []


def test_nul_in_name(tmp_path: Path) -> None:
    ti, data = reg("x")
    ti.pax_headers = {"path": "a\x00b"}
    err = refused(tar_of((ti, data)), tmp_path)
    assert err.reason == "name has a NUL byte"


@posix_only
def test_no_write_through_links(tmp_path: Path) -> None:
    dest = tmp_path / "dest"
    dest.mkdir()
    outside = tmp_path / "outside"
    outside.mkdir()
    (dest / "ext").symlink_to(outside)
    (outside / "secret").write_bytes(b"secret")
    # A parent that is a link of the host.
    err = refused(tar_of(reg("ext/f", b"x")), dest)
    assert err.reason == "parent ext is a symbolic link"
    # A parent that is a link of the stream.
    err = refused(tar_of(folder("sub"), link("l", "sub"), reg("l/f", b"x")), dest)
    assert err.reason == "parent l is a symbolic link"
    # A link target that goes through a link of the host.
    err = refused(tar_of(link("l2", "ext/secret")), dest)
    assert err.reason == "link target goes through ext, a link that is not in the stream"
    # A hard link to a file of the host.
    (dest / "host-file").write_bytes(b"host")
    err = refused(tar_of(link("h", "host-file", tarfile.LNKTYPE)), dest)
    assert "is not a file of this stream" in err.reason
    assert list(outside.iterdir()) == [outside / "secret"]
    assert (outside / "secret").read_bytes() == b"secret"


@posix_only
def test_replace_rules(tmp_path: Path) -> None:
    (tmp_path / "d").mkdir()
    err = refused(tar_of(reg("d", b"x")), tmp_path)
    assert err.reason == "d is a folder"
    (tmp_path / "f").write_bytes(b"old")
    err = refused(tar_of(folder("f")), tmp_path)
    assert err.reason == "f exists and is not a folder"
    err = refused(tar_of(reg("f/x")), tmp_path)
    assert err.reason == "parent f is not a folder"
    # A file or a link of dest is replaced, not written through.
    (tmp_path / "other").write_bytes(b"other")
    (tmp_path / "l").symlink_to("other")
    os.link(tmp_path / "other", tmp_path / "hl")
    extract_tar(tar_of(reg("f", b"new"), reg("l", b"new l"), reg("hl", b"new hl")), tmp_path)
    assert (tmp_path / "f").read_bytes() == b"new"
    assert not (tmp_path / "l").is_symlink()
    assert (tmp_path / "l").read_bytes() == b"new l"
    assert (tmp_path / "hl").read_bytes() == b"new hl"
    assert (tmp_path / "other").read_bytes() == b"other"


@posix_only
def test_existing_link_out_of_dest(tmp_path: Path) -> None:
    # A link of dest that points out of dest is replaced, as in Go: the
    # file out of dest does not change.
    dest = tmp_path / "dest"
    dest.mkdir()
    (tmp_path / "outside").write_bytes(b"outside")
    (dest / "f").symlink_to(tmp_path / "outside")
    (dest / "l").symlink_to(tmp_path / "outside")
    extract_tar(tar_of(reg("f", b"new"), link("l", "f")), dest)
    assert not (dest / "f").is_symlink()
    assert (dest / "f").read_bytes() == b"new"
    assert os.readlink(dest / "l") == "f"
    assert (tmp_path / "outside").read_bytes() == b"outside"


@posix_only
def test_folder_modes(tmp_path: Path) -> None:
    (tmp_path / "old").mkdir(mode=0o700)
    os.chmod(tmp_path / "old", 0o700)
    before = (tmp_path / "old").stat().st_mtime
    extract_tar(tar_of(folder("old", 0o777), folder("new", 0o2750), reg("new/f")), tmp_path)
    # A folder of the host keeps its mode and its time.
    assert stat.S_IMODE((tmp_path / "old").stat().st_mode) == 0o700
    assert (tmp_path / "old").stat().st_mtime == before
    # The setgid bit is removed.
    assert stat.S_IMODE((tmp_path / "new").stat().st_mode) == 0o750
    assert (tmp_path / "new").stat().st_mtime == MTIME


def test_limits(tmp_path: Path) -> None:
    data = tar_of(reg("a", b"x" * 10), reg("b", b"y" * 10))
    with pytest.raises(TarStreamError, match="more than 15 bytes of file data"):
        extract_tar(data, tmp_path, max_bytes=15)
    assert (tmp_path / "a").read_bytes() == b"x" * 10
    assert not (tmp_path / "b").exists()
    with pytest.raises(TarStreamError, match="more than 1 entries"):
        extract_tar(data, tmp_path, max_entries=1)
    extract_tar(data, tmp_path, max_bytes=-1, max_entries=-1)
    assert (tmp_path / "b").read_bytes() == b"y" * 10


def test_on_refused(tmp_path: Path) -> None:
    data = tar_of(reg("ok1", b"1"), reg("../bad"), special("fifo", tarfile.FIFOTYPE), reg("ok2", b"2"))
    seen: list[UnsafeEntryError] = []
    extract_tar(data, tmp_path, on_refused=seen.append)
    assert [(e.name, e.reason) for e in seen] == [
        ("../bad", 'name has a ".." element'),
        ("fifo", "FIFOs are not allowed"),
    ]
    assert sorted(p.name for p in tmp_path.iterdir()) == ["ok1", "ok2"]

    class Stop(Exception):
        pass

    def stop(err: UnsafeEntryError) -> None:
        raise Stop(err.name)

    d = tmp_path / "2"
    d.mkdir()
    with pytest.raises(Stop):
        extract_tar(data, d, on_refused=stop)
    assert sorted(p.name for p in d.iterdir()) == ["ok1"]


def test_sparse_files(tmp_path: Path) -> None:
    old, _ = reg("sparse")
    old.type = tarfile.GNUTYPE_SPARSE
    err = refused(tar_of(reg("a"), (old, b""), fmt=tarfile.GNU_FORMAT), tmp_path)
    assert (err.name, err.reason) == ("sparse", "sparse files are not supported")
    pax, _ = reg("pax-sparse")
    pax.pax_headers = {
        "GNU.sparse.major": "1",
        "GNU.sparse.minor": "0",
        "GNU.sparse.name": "pax-sparse",
        "GNU.sparse.realsize": "10",
    }
    err = refused(tar_of((pax, b"")), tmp_path)
    assert err.reason == "sparse files are not supported"


def test_large_header(tmp_path: Path) -> None:
    ti, data = reg("f")
    ti.pax_headers = {"comment": "x" * (1 << 20)}
    with pytest.raises(TarStreamError, match="a tar header is larger than 1 MiB"):
        extract_tar(tar_of((ti, data)), tmp_path)
    with pytest.raises(TarStreamError):
        first_header(tar_of((ti, data)))


def test_global_headers_are_skipped(tmp_path: Path) -> None:
    # tarfile adds the records of a global PAX header to each later entry.
    # extract_tar skips global headers, as Go's ExtractTar does: a "path"
    # record does not rename the entries.
    data = tar_of(reg("a", b"1"), reg("b", b"2"), pax_headers={"path": "zzz", "comment": "x" * 1000})
    assert data[156:157] == tarfile.XGLTYPE
    extract_tar(data, tmp_path)
    assert sorted(p.name for p in tmp_path.iterdir()) == ["a", "b"]
    hdr = first_header(data)
    assert hdr is not None
    assert hdr.name == "a"


def _long_name_header(name: bytes) -> bytes:
    ti = tarfile.TarInfo("././@LongLink")
    ti.type = tarfile.GNUTYPE_LONGNAME
    ti.size = len(name) + 1
    block = name + b"\0"
    return ti.tobuf(format=tarfile.USTAR_FORMAT) + block + b"\0" * (-len(block) % 512)


def test_too_many_headers_for_one_entry(tmp_path: Path) -> None:
    # tarfile keeps each header of an entry in memory: a long chain is
    # refused before it uses much memory.
    body, _ = reg("f")
    end = body.tobuf(format=tarfile.USTAR_FORMAT) + b"\0" * 1024
    ok = _long_name_header(b"long-" * 30) * 3 + end
    extract_tar(ok, tmp_path)
    assert [p.name for p in tmp_path.iterdir()] == ["long-" * 30]
    bad = _long_name_header(b"x" * 1000) * 9 + end
    with pytest.raises(TarStreamError, match="too many headers for one entry"):
        extract_tar(bad, tmp_path)
    with pytest.raises(TarStreamError, match="too many headers for one entry"):
        first_header(bad)


def test_bad_header_after_an_entry(tmp_path: Path) -> None:
    # tarfile reads a bad header after the first entry as the end of the
    # stream. extract_tar raises an error, as Go's archive/tar does.
    entry = tar_of(reg("a", b"1"), fmt=tarfile.USTAR_FORMAT)[:1024]
    for rest in (b"x" * 512, b"\0" * 100, b"y" * 100):
        with pytest.raises(TarStreamError, match="read the tar stream: bad tar header"):
            extract_tar(entry + rest, tmp_path)
    # The end of the stream with no end blocks is not an error.
    extract_tar(entry, tmp_path)


def test_bad_streams(tmp_path: Path) -> None:
    with pytest.raises(TarStreamError, match="read the tar stream"):
        extract_tar(b"x" * 1024, tmp_path)
    data = tar_of(reg("f", b"z" * 5000))
    with pytest.raises(TarStreamError, match="read the tar stream"):
        extract_tar(data[:2048], tmp_path)

    # An error of the source goes to the caller as it is.
    def broken() -> Iterator[bytes]:
        yield data[:700]
        raise RequestError("the connection broke")

    with pytest.raises(RequestError, match="the connection broke"):
        extract_tar(broken(), tmp_path)


def test_first_header() -> None:
    data = tar_of(reg("first.txt", b"abc", 0o640), reg("second"), pax_headers={"comment": "global"})
    hdr = first_header(data)
    assert hdr is not None
    assert (hdr.name, hdr.size, stat.S_IMODE(hdr.mode), hdr.isfile()) == ("first.txt", 3, 0o640, True)
    hdr = first_header(tar_of(link("l", "t")))
    assert hdr is not None
    assert (hdr.name, hdr.linkname, hdr.issym()) == ("l", "t", True)


@pytest.mark.parametrize(
    ("name", "ok"),
    [
        ("a/b.txt", True),
        ("./a//b/", True),
        ("../x", True),
        (".bashrc", True),
        ("con2", True),
        ("console", True),
        ("COM10", True),
        ("émoji-\U0001f600", True),
        ("a" * 255, True),
        ("\U0001f600" * 127, True),
        ("a/b.", False),
        ("a/b ", False),
        ("a/x:y", False),
        ("a/b\\c", False),
        ("a<b", False),
        ("a|b", False),
        ("a?b", False),
        ("a*b", False),
        ("a\x01b", False),
        ("a\x7fb", False),
        ("a\udcffb", False),
        ("CON", False),
        ("a/Nul.txt", False),
        ("aux.tar.gz", False),
        ("lpt\u00b9", False),
        ("CONIN$", False),
        ("nul .txt", False),
        ("a" * 256, False),
        ("\U0001f600" * 128, False),
    ],
)
def test_check_windows_name(name: str, ok: bool) -> None:
    reason = check_windows_name(name)
    assert (reason == "") == ok, reason


def test_windows_rules(tmp_path: Path) -> None:
    for entry, reason in [
        (reg("a:b"), "has a colon"),
        (reg("dir/con.txt"), "is a device name on Windows"),
        (reg("x."), "ends with a dot or a space"),
    ]:
        err = refused(tar_of(entry), tmp_path, _windows=True)
        assert reason in err.reason
    # The rules apply to the name after the rename.
    err = refused(tar_of(reg("box/f")), tmp_path, rename="nul", _windows=True)
    assert "device name" in err.reason
    err = refused(tar_of(reg("Read.me"), reg("READ.ME")), tmp_path, _windows=True)
    assert "only in case" in err.reason
    err = refused(tar_of(link("l", "aux")), tmp_path, _windows=True)
    assert "the link target has a name that Windows cannot keep" in err.reason
    assert "aux" not in err.reason


def bad_tar_bytes() -> st.SearchStrategy[bytes]:
    base = tar_of(folder("d"), reg("d/f", b"data" * 50), link("d/l", "f"), link("d/h", "d/f", tarfile.LNKTYPE))

    @st.composite
    def mutated(draw: st.DrawFn) -> bytes:
        data = bytearray(base)
        for _ in range(draw(st.integers(1, 8))):
            i = draw(st.integers(0, len(data) - 1))
            data[i] = draw(st.integers(0, 255))
        cut = draw(st.integers(0, len(data)))
        return bytes(data[:cut])

    return st.one_of(st.binary(max_size=2048), mutated())


@settings(max_examples=200)
@given(bad_tar_bytes())
def test_any_bytes(data: bytes) -> None:
    # Any stream gives only the errors of the stream, and writes nothing out
    # of dest.
    with tempfile.TemporaryDirectory() as parent:
        dest = Path(parent) / "dest"
        dest.mkdir()
        with contextlib.suppress(TarStreamError, UnsafeEntryError):
            extract_tar(data, dest)
        assert [p.name for p in Path(parent).iterdir()] == ["dest"]
        with contextlib.suppress(TarStreamError, UnsafeEntryError):
            first_header(data)


def test_copy_from_the_fake(fake: Fake, tmp_path: Path) -> None:
    with Client(fake.host) as c:
        with c.copy_from("sdk-claude", "/home/sdk/hello.txt") as stream:
            extract_tar(stream, tmp_path, rename="hello.txt")
        assert (tmp_path / "hello.txt").read_text() == "hello from the SDK fake\n"
        hdr = c.stat("sdk-claude", "/home/sdk/hello.txt")
        assert (hdr.name, hdr.size, hdr.isfile()) == ("hello.txt", 24, True)
        with pytest.raises(SandpitError) as info:
            c.stat("sdk-claude", "/home/sdk/nope")
        assert info.value.code == "not_found"
        with pytest.raises(SandpitError) as info:
            c.copy_from("no-such-sandbox", "/x")
        assert info.value.code == "not_found"


def test_copy_to_the_fake(fake: Fake) -> None:
    with Client(fake.host) as c:
        c.copy_to("sdk-claude", "/home/sdk", tar_of(reg("up.txt", b"up")))
        c.copy_to("sdk-claude", "/home/sdk", io.BytesIO(tar_of(reg("up.txt", b"up"))))
        c.copy_to("sdk-claude", "/home/sdk", iter([tar_of(reg("up.txt", b"up"))]))
        with pytest.raises(SandpitError) as info:
            c.copy_to("sdk-claude", "/home/sdk", b"not a tar stream" * 64)
        assert info.value.code == "invalid_argument"


async def test_async_copy(fake: Fake, tmp_path: Path) -> None:
    async with AsyncClient(fake.host) as c:
        async with await c.copy_from("sdk-claude", "/home/sdk/hello.txt") as stream:
            await extract_tar_async(stream, tmp_path, rename="greeting.txt")
        assert (tmp_path / "greeting.txt").read_text() == "hello from the SDK fake\n"
        hdr = await c.stat("sdk-claude", "/home/sdk/hello.txt")
        assert hdr.name == "hello.txt"
        with pytest.raises(SandpitError) as info:
            await c.stat("sdk-claude", "/home/sdk/nope")
        assert info.value.code == "not_found"

        async def body() -> AsyncIterator[bytes]:
            yield tar_of(reg("up.txt", b"up"))

        await c.copy_to("sdk-claude", "/home/sdk", body())


async def test_async_extract_cancel(tmp_path: Path) -> None:
    head = tar_of(reg("big", b"\0" * (1 << 20)))[:4096]

    async def source() -> AsyncIterator[bytes]:
        yield head
        await anyio.sleep_forever()

    with anyio.move_on_after(0.5) as scope:
        await extract_tar_async(source(), tmp_path)
    assert scope.cancelled_caught
    with pytest.raises(TypeError):
        await extract_tar_async(b"bytes", tmp_path)  # type: ignore[arg-type]
