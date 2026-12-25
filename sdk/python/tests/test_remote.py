"""Tests of the token and of mutual TLS against the fake daemon."""

from __future__ import annotations

import datetime
import json
import os
import shutil
import sys
from collections.abc import Iterator
from pathlib import Path
from typing import Any

import pytest

from conftest import Fake, error_text, start_fake
from sandpit_sdk import (
    TLS_BUNDLE_FORMAT,
    Client,
    Reason,
    SandpitError,
    TLSBundleError,
    TLSOptions,
    UnreachableError,
    is_forbidden,
    is_unauthenticated,
    parse_tls_bundle,
    read_tls_bundle,
)
from sandpit_sdk._x509 import parse_certificate, pem_blocks

pytestmark = pytest.mark.skipif(sys.platform == "win32", reason="the fake daemon runs on Linux and macOS")


@pytest.fixture(scope="module")
def token_fake() -> Iterator[Fake]:
    f = start_fake("--require-token", "--scope", "read")
    yield f
    f.stop()


@pytest.fixture(scope="module")
def tls_fake() -> Iterator[Fake]:
    f = start_fake("--tls", "127.0.0.1:0")
    yield f
    f.stop()


@pytest.fixture
def bundle_path(tls_fake: Fake) -> str:
    return tls_fake.env["SANDPIT_TLS_BUNDLE"]


def test_token_unauthenticated(token_fake: Fake) -> None:
    with Client(token_fake.host) as none:
        with pytest.raises(SandpitError) as info:
            none.health()
        assert is_unauthenticated(info.value)
        assert info.value.status == 401
    with Client(token_fake.host, token="sandpit_AAAAAAAAAAAAAAAA_wrong") as wrong:
        with pytest.raises(SandpitError) as info:
            wrong.health()
        assert is_unauthenticated(info.value)
        assert "sandpit_AAAAAAAAAAAAAAAA_wrong" not in error_text(info.value)


def test_token_and_scope(token_fake: Fake) -> None:
    assert token_fake.token.startswith("sandpit_")
    env = {"SANDPIT_HOST": token_fake.host, "SANDPIT_TOKEN": token_fake.token}
    with Client.from_env(env) as sp:
        assert sp.system_info().version
        assert [s.name for s in sp.list_sandboxes()]
        with pytest.raises(SandpitError) as info:
            sp.create_sandbox({"agent": "shell", "mode": "mountless"})
        assert is_forbidden(info.value)
        assert info.value.reason == Reason.INSUFFICIENT_SCOPE
        assert token_fake.token not in error_text(info.value)
        assert token_fake.token not in repr(sp)


def test_tls_from_env(tls_fake: Fake) -> None:
    host = tls_fake.host
    assert host.startswith("tcp://127.0.0.1:")
    env = {"SANDPIT_HOST": host, "SANDPIT_TLS_BUNDLE": tls_fake.env["SANDPIT_TLS_BUNDLE"]}
    with Client.from_env(env) as sp:
        assert sp.remote
        assert sp.socket == ""
        assert sp.base_url == host.replace("tcp://", "https://")
        info = sp.system_info()
        assert info.client is not None
        assert info.client.transport == "tls"
        assert len(sp.list_sandboxes()) > 0
        assert tls_fake.token not in repr(sp)


def test_tls_options_and_token(tls_fake: Fake, bundle_path: str) -> None:
    b = read_tls_bundle(bundle_path)
    assert b.host == tls_fake.host
    assert b.token == tls_fake.token
    opts = TLSOptions(cert=b.cert_pem, key=b.key_pem, ca=b.ca_pem)
    assert "PRIVATE KEY" not in repr(opts)
    assert b.token not in repr(b)
    assert "PRIVATE KEY" not in repr(b)
    with Client(tls_fake.host, token=tls_fake.token, tls=opts) as sp:
        assert sp.health().status
    # The bundle gives the token when there is no token.
    with Client(tls_fake.host, tls_bundle=bundle_path) as sp:
        assert sp.health().status


def test_tls_with_no_token(tls_fake: Fake, bundle_path: str) -> None:
    b = read_tls_bundle(bundle_path)
    with Client(tls_fake.host, tls=b.tls_options()) as sp:
        with pytest.raises(SandpitError) as info:
            sp.health()
        assert is_unauthenticated(info.value)


def test_tls_server_certificate_of_another_ca(tls_fake: Fake, bundle_path: str) -> None:
    b = read_tls_bundle(bundle_path)
    # The client certificate is not a CA of the server certificate.
    opts = TLSOptions(cert=b.cert_pem, key=b.key_pem, ca=b.cert_pem)
    with Client(tls_fake.host, token=tls_fake.token, tls=opts) as sp:
        with pytest.raises(UnreachableError) as info:
            sp.health()
        assert info.value.socket == tls_fake.host
        text = error_text(info.value)
        assert tls_fake.token not in text
        assert "PRIVATE KEY" not in text
    # The CA certificates of the system do not know the CA of the fake.
    system_ca = TLSOptions(cert=b.cert_pem, key=b.key_pem)
    with Client(tls_fake.host, token=tls_fake.token, tls=system_ca) as sp, pytest.raises(UnreachableError):
        sp.health()
    # The name in the server certificate is not this name.
    opts = TLSOptions(cert=b.cert_pem, key=b.key_pem, ca=b.ca_pem, servername="other.example")
    with Client(tls_fake.host, token=tls_fake.token, tls=opts) as sp, pytest.raises(UnreachableError):
        sp.health()


def test_tls_bundle_that_other_users_can_read(tls_fake: Fake, bundle_path: str, tmp_path: Path) -> None:
    p = tmp_path / "open.json"
    shutil.copyfile(bundle_path, p)
    os.chmod(p, 0o644)
    with pytest.raises(TLSBundleError, match="chmod 600"):
        read_tls_bundle(p)
    with pytest.raises(TLSBundleError):
        Client(tls_fake.host, tls_bundle=p)
    os.chmod(p, 0o600)
    assert read_tls_bundle(p).raw["format"] == TLS_BUNDLE_FORMAT


def test_tls_bundle_that_is_not_a_regular_file_or_too_large(tmp_path: Path) -> None:
    with pytest.raises(TLSBundleError, match="not a regular file"):
        read_tls_bundle(tmp_path)
    big = tmp_path / "big.json"
    big.write_bytes(b" " * (64 * 1024 + 1))
    os.chmod(big, 0o600)
    with pytest.raises(TLSBundleError, match="larger than 65536 bytes"):
        read_tls_bundle(big)
    fifo = tmp_path / "fifo"
    os.mkfifo(fifo, 0o600)
    with pytest.raises(TLSBundleError, match="not a regular file"):
        read_tls_bundle(fifo)
    with pytest.raises(TLSBundleError, match="read the TLS bundle"):
        read_tls_bundle(tmp_path / "none.json")
    link = tmp_path / "link.json"
    link.symlink_to(big)
    with pytest.raises(TLSBundleError, match="larger than 65536 bytes"):
        read_tls_bundle(link)


def test_tls_bundle_fields(bundle_path: str) -> None:
    text = Path(bundle_path).read_text()
    good: dict[str, Any] = json.loads(text)
    assert parse_tls_bundle(text).host == good["host"]
    assert parse_tls_bundle(text.encode()).token_id == good["token"]["token"]["id"]

    def bad(**change: Any) -> str:
        with pytest.raises(TLSBundleError) as info:
            parse_tls_bundle(json.dumps({**good, **change}))
        return str(info.value)

    token = good["token"]
    assert 'has the format "sandpit-tls-client/2"' in bad(format="sandpit-tls-client/2")
    assert "not a valid tcp://host:port" in bad(host="ssh://server")
    assert "not a valid tcp://host:port" in bad(host="tcp://server")
    assert "no token" in bad(token={**token, "value": ""})
    assert "not allowed" in bad(token={**token, "value": "bad value"})
    assert "another token" in bad(token={**token, "token": {**token["token"], "id": "another"}})
    assert "no valid CA" in bad(ca_pem="nothing")
    assert "certificate or its key" in bad(key_pem=good["ca_pem"])
    assert "certificate or its key" in bad(cert_pem=good["ca_pem"])
    for data in ("[1]", "{", "[" * 60_000, '"\\ud800"'):
        with pytest.raises(TLSBundleError, match="not a valid JSON object"):
            parse_tls_bundle(data)
    with pytest.raises(TLSBundleError, match="larger than 65536 bytes"):
        parse_tls_bundle(" " * (64 * 1024 + 1))
    for msg in (bad(ca_pem="x"), bad(key_pem="y"), bad(cert_pem="z"), bad(format="\x1b[31m")):
        assert token["value"] not in msg
        assert "PRIVATE KEY" not in msg
        assert "\x1b" not in msg


def test_tls_token_id_in_the_certificate(bundle_path: str) -> None:
    b = read_tls_bundle(bundle_path)
    certs = pem_blocks(b.cert_pem, "CERTIFICATE")
    assert certs
    info = parse_certificate(certs[0])
    assert f"sandpit:token:{b.token_id}" in info.uris
    assert info.not_after == b.not_after
    assert info.not_after.tzinfo is not None


def test_tls_expired_certificate(bundle_path: str, tmp_path: Path) -> None:
    p = tmp_path / "bundle.json"
    shutil.copyfile(bundle_path, p)
    os.chmod(p, 0o600)
    with pytest.raises(TLSBundleError, match="expired at"):
        read_tls_bundle(p, datetime.datetime(2999, 1, 1, tzinfo=datetime.UTC))
    assert read_tls_bundle(p, datetime.datetime(2000, 1, 1, tzinfo=datetime.UTC)).host
    with pytest.raises(ValueError, match="time zone"):
        read_tls_bundle(p, datetime.datetime(2999, 1, 1))


def test_tls_options_are_checked(tls_fake: Fake, bundle_path: str) -> None:
    b = read_tls_bundle(bundle_path)
    with pytest.raises(TLSBundleError, match="no client certificate"):
        Client(tls_fake.host, token=tls_fake.token, tls=TLSOptions(cert="", key=""))
    with pytest.raises(TLSBundleError, match="CA certificate that is not valid"):
        Client(tls_fake.host, token=tls_fake.token, tls=TLSOptions(cert=b.cert_pem, key=b.key_pem, ca="nothing"))
    with pytest.raises(TLSBundleError, match="certificate or its key") as info:
        Client(tls_fake.host, token=tls_fake.token, tls=TLSOptions(cert=b.cert_pem, key=b.ca_pem, ca=b.ca_pem))
    assert "PRIVATE KEY" not in error_text(info.value)
