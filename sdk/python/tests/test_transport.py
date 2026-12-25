"""Tests of the transport and the request rules, against a local test server.

The test server copies the rules of the daemon that the fake daemon does
not have, for example the refusal of the headers of a web browser.
"""

from __future__ import annotations

import datetime
import json
import os
import re
import time
from collections.abc import Callable, Iterator
from typing import Any

import httpx2
import pytest

from conftest import DROP, Answer, Raw, Recorded, TestServer, error_text, json_answer
from sandpit_sdk import (
    AsyncClient,
    Client,
    DaemonTransport,
    RequestError,
    SandpitError,
    is_browser_header,
    parse_host,
)
from sandpit_sdk._generated.api.system import get_health

OPERATION = {"id": "op-1", "kind": "sandbox.create", "state": "running", "created_at": "2026-01-01T00:00:00Z"}

FORBIDDEN = json_answer(403, {"code": "forbidden", "message": "the daemon does not accept requests from web browsers"})


@pytest.fixture
def sp(server: TestServer) -> Iterator[Client]:
    with Client(server.host, token="sandpit_test", poll_interval=(0.005, 0.02)) as c:
        yield c


def refuse_browsers(ok: Answer) -> Any:
    # The rule of the daemon (internal/server/impl.go): it refuses a
    # request with an Origin header or a Sec-Fetch-Site or Sec-Fetch-Mode
    # header.
    def handler(r: Recorded) -> Answer:
        if "origin" in r.headers or r.headers.get("sec-fetch-site") or r.headers.get("sec-fetch-mode"):
            return FORBIDDEN
        return ok

    return handler


def test_retry_with_the_same_key(sp: Client, server: TestServer) -> None:
    def handler(r: Recorded) -> Any:
        return DROP if len(server.requests) < 3 else json_answer(202, OPERATION)

    server.handler = handler
    op = sp.create_sandbox({"agent": "shell"})
    assert op.id == "op-1"
    assert len(server.requests) == 3
    keys = {r.headers["idempotency-key"] for r in server.requests}
    assert len(keys) == 1
    assert re.fullmatch(r"[0-9a-f]{32}", keys.pop())


def test_retry_stops_after_three_attempts(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: DROP
    with pytest.raises(RequestError, match=r"^request to the Sandpit daemon failed: ") as info:
        sp.create_sandbox({"agent": "shell"})
    assert info.value.retryable
    assert len(server.requests) == 3


def test_no_retry_with_no_key(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: DROP
    with pytest.raises(RequestError):
        sp.get_sandbox("x")
    assert len(server.requests) == 1


def test_no_retry_after_an_error_answer(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: json_answer(409, {"code": "conflict", "message": "name in use"})
    with pytest.raises(SandpitError) as info:
        sp.create_sandbox({"agent": "shell"})
    assert info.value.code == "conflict"
    assert info.value.status == 409
    assert len(server.requests) == 1


def test_error_answer_is_cut_at_64_kib(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: json_answer(500, {"code": "internal", "message": "y" * 200_000})
    with pytest.raises(SandpitError) as info:
        sp.get_sandbox("x")
    assert info.value.status == 500
    # The JSON body is cut, so the SDK uses the first 200 characters of its text.
    assert len(info.value.message.encode()) < 300


def test_answer_larger_than_the_limit(server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, {"id": "x", "name": "y" * 5000})
    with Client(server.host, max_response_bytes=1000) as c:
        with pytest.raises(RequestError, match="^the answer of the daemon is larger than 1000 bytes$"):
            c.get_sandbox("x")
        # request with no limit reads the whole answer.
        r = c.request("GET", "/v1/sandboxes/x", max_response_bytes=None)
        assert len(r.content) > 5000
        with pytest.raises(RequestError, match="larger than 100 bytes"):
            c.request("GET", "/v1/sandboxes/x", max_response_bytes=100)
        with c.stream("GET", "/v1/sandboxes/x") as s:
            assert len(s.read()) > 5000


def test_body_that_is_not_json_is_not_in_the_error(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: Answer(200, b"{not json secret-body", {"Content-Type": "application/json"})
    with pytest.raises(RequestError, match="^the answer of the daemon is not valid JSON$") as info:
        sp.get_sandbox("x")
    assert "secret-body" not in error_text(info.value)


def test_answer_that_does_not_match_the_api(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, {"secret-field": "secret-value"})
    with pytest.raises(RequestError, match="does not match the API") as info:
        sp.get_sandbox("x")
    assert "secret-value" not in error_text(info.value)


def test_no_redirect(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: Answer(307, b"", {"Location": "http://example.invalid/steal"})
    with pytest.raises(SandpitError) as info:
        sp.get_sandbox("x")
    assert info.value.status == 307
    assert len(server.requests) == 1
    r = sp.request("GET", "/v1/sandboxes/x")
    assert r.status_code == 307
    assert len(server.requests) == 2


def test_unexpected_status_or_no_body(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, OPERATION)
    with pytest.raises(SandpitError, match=r"^unexpected answer from the daemon \(HTTP 200\)$"):
        sp.create_sandbox({"agent": "shell"})
    server.handler = lambda r: Answer(200)
    with pytest.raises(SandpitError, match=r"^unexpected answer from the daemon \(HTTP 200\)$"):
        sp.get_sandbox("x")
    server.handler = lambda r: Answer(502, b"Bad \x1b[31mgateway\x07")
    with pytest.raises(SandpitError) as info:
        sp.remove_kit("k")
    assert info.value.status == 502
    assert info.value.message == "the daemon answered HTTP 502: Bad  [31mgateway"
    server.handler = lambda r: Answer(500)
    with pytest.raises(SandpitError, match="^the daemon answered HTTP 500: Internal Server Error$"):
        sp.delete_token("t")


def test_connection_that_breaks_in_the_answer(sp: Client, server: TestServer) -> None:
    head = b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n"
    server.handler = lambda r: Raw(head + b'{"id": "secret')
    with pytest.raises(RequestError) as info:
        sp.get_sandbox("x")
    assert "secret" not in error_text(info.value)
    server.handler = lambda r: Raw(b"NOT HTTP secret-header\r\n\r\n")
    with pytest.raises(RequestError, match="^the answer of the daemon is not valid HTTP$") as info:
        sp.get_sandbox("x")
    assert "secret" not in error_text(info.value)


def test_stream_that_breaks(sp: Client, server: TestServer) -> None:
    head = b"HTTP/1.1 200 OK\r\nContent-Type: application/x-tar\r\nContent-Length: 100000\r\n\r\n"
    server.handler = lambda r: Raw(head + b"x" * 1000)
    with sp.export_sandbox("sb1") as s, pytest.raises(RequestError) as info:
        s.read()
    assert info.value.retryable


def test_failed_operation_in_wait(sp: Client, server: TestServer) -> None:
    states = [
        {**OPERATION, "state": "running", "progress": "pull"},
        {**OPERATION, "state": "running", "progress": "pull"},
        {**OPERATION, "state": "running", "progress": "unpack"},
        {
            **OPERATION,
            "state": "failed",
            "error": {
                "code": "conflict",
                "message": "the name \x1b]0;x\x07is in use",
                "hint": "use\nanother name",
                "reason": "name_in_use",
            },
        },
    ]

    def handler(r: Recorded) -> Answer:
        return json_answer(200, states[min(len(server.requests), len(states)) - 1])

    server.handler = handler
    seen: list[tuple[str, str]] = []

    def progress(op: Any) -> None:
        seen.append((str(op.state), op.progress if isinstance(op.progress, str) else ""))

    with pytest.raises(SandpitError) as info:
        sp.wait("op-1", on_progress=progress)
    err = info.value
    assert err.code == "conflict"
    assert err.status == 409
    assert err.message == "the name  ]0;x is in use"
    assert err.hint == "use\nanother name"
    assert err.reason == "name_in_use"
    assert err.operation is not None and err.operation.id == "op-1"
    assert seen == [("running", "pull"), ("running", "unpack"), ("failed", "")]
    assert [r.path for r in server.requests] == ["/v1/operations/op-1"] * 4


def wait_answers(server: TestServer, answers: list[dict[str, Any]]) -> None:
    server.handler = lambda r: json_answer(200, {**OPERATION, **answers[min(len(server.requests), len(answers)) - 1]})


FOLLOW = [
    {"revision": 2},
    {"revision": 4, "progress": "unpack"},
    {"revision": 5, "state": "succeeded"},
]
FOLLOW_QUERIES = ["wait=30&revision=0", "wait=30&revision=2", "wait=30&revision=4"]


def test_wait_follows_the_revision(server: TestServer) -> None:
    wait_answers(server, FOLLOW)
    # The poll interval of an hour would stop the test.
    with Client(server.host, poll_interval=(3600, 3600)) as c:
        assert c.wait("op-1").state == "succeeded"
    assert [r.query for r in server.requests] == FOLLOW_QUERIES


@pytest.mark.anyio
async def test_async_wait_follows_the_revision(server: TestServer) -> None:
    wait_answers(server, FOLLOW)
    async with AsyncClient(server.host, poll_interval=(3600, 3600)) as c:
        assert (await c.wait("op-1")).state == "succeeded"
    assert [r.query for r in server.requests] == FOLLOW_QUERIES


def test_wait_polls_a_daemon_that_does_not_wait(server: TestServer) -> None:
    # An older daemon gives no revision. A daemon that stops answers at once
    # with the same revision.
    for answer in ({}, {"revision": 1}):
        server.requests.clear()
        wait_answers(server, [answer, answer, answer, {**answer, "state": "succeeded"}])
        start = time.monotonic()
        with Client(server.host, poll_interval=(0.05, 0.05)) as c:
            assert c.wait("op-1").state == "succeeded"
        assert time.monotonic() - start >= 0.09
        assert len(server.requests) == 4


def test_wait_is_shorter_than_the_timeout(server: TestServer) -> None:
    for timeout, want in ((10, 5), (0.5, 0), (600, 30)):
        server.requests.clear()
        wait_answers(server, [{"revision": 1, "state": "succeeded"}])
        with Client(server.host, timeout=timeout) as c:
            c.wait("op-1")
        assert server.requests[0].query == f"wait={want}&revision=0"


def test_wait_for_an_operation_with_no_error(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, {**OPERATION, "state": "failed"})
    with pytest.raises(SandpitError, match="^operation sandbox.create failed$") as info:
        sp.wait("op-1")
    assert info.value.code == "internal"


def test_unknown_operation_state_is_polled(sp: Client, server: TestServer) -> None:
    def handler(r: Recorded) -> Answer:
        state = "paused" if len(server.requests) < 3 else "succeeded"
        return json_answer(200, {**OPERATION, "state": state})

    server.handler = handler
    assert sp.wait("op-1").state == "succeeded"
    assert len(server.requests) == 3


def test_patch_error_and_limit(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: json_answer(409, {"code": "conflict", "message": "the sandbox is not in review mode"})
    with pytest.raises(SandpitError) as info:
        sp.sandbox_patch("x")
    assert info.value.code == "conflict"
    patch = b"diff --git a/x b/x\n" * 100
    server.handler = lambda r: Answer(200, patch, {"Content-Type": "text/x-diff; charset=utf-8"})
    assert sp.sandbox_patch_text("x") == patch.decode()
    with pytest.raises(RequestError, match="^the patch is larger than 100 bytes$"):
        sp.sandbox_patch_text("x", max_bytes=100)
    server.handler = lambda r: Answer(200, b"\xff\xfe bad utf-8", {"Content-Type": "text/x-diff"})
    assert sp.sandbox_patch_text("x") == "\ufffd\ufffd bad utf-8"


def test_user_agent_and_no_token(server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, {"status": "ok"})
    with Client(server.host, token="", user_agent="my-tool/1.0") as c:
        c.request("GET", "/v1/system/health")
    r = server.requests[0]
    assert r.headers["user-agent"] == "my-tool/1.0"
    assert "authorization" not in r.headers
    assert r.headers["accept-encoding"] == "identity"
    with Client(server.host) as c:
        c.health()
    assert re.fullmatch(r"sandpit-py/\d+\.\d+\.\d+\S*", server.requests[1].headers["user-agent"])


def test_authorization_of_the_caller_is_kept(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, {"status": "ok"})
    sp.request("GET", "/v1/system/health", headers={"authorization": "Bearer sandpit_other"})
    r = server.requests[0]
    assert r.headers["authorization"] == "Bearer sandpit_other"
    assert [k for k, _ in r.raw_headers if k.lower() == "authorization"] == ["authorization"]


def test_no_header_of_a_web_browser(sp: Client, server: TestServer) -> None:
    server.handler = refuse_browsers(json_answer(200, {"status": "ok"}))
    browser = {"Origin": "https://example.com", "Sec-Fetch-Site": "cross-site", "Sec-Fetch-Dest": "empty"}
    assert sp.health().status == "ok"
    assert sp.request("GET", "/v1/system/health", headers=browser).status_code == 200
    assert sp.http.get("/v1/system/health", headers=browser).status_code == 200
    with sp.stream("GET", "/v1/system/health", headers={"sec-fetch-mode": "cors"}) as s:
        assert s.response.status_code == 200
        s.read()
    # The generated client with the headers of a browser on the httpx2 client.
    sp.http.headers["Origin"] = "https://example.com"
    assert get_health.sync_detailed(client=sp.raw).status_code == 200
    assert len(server.requests) == 5
    for r in server.requests:
        assert [k for k, _ in r.raw_headers if is_browser_header(k)] == []
        assert r.headers["user-agent"].startswith("sandpit-py/")
        assert r.headers["authorization"] == "Bearer sandpit_test"


def test_raw_client_makes_no_connection_of_its_own(sp: Client, server: TestServer) -> None:
    for call in (
        lambda: sp.raw.with_headers({"Origin": "https://example.com"}),
        lambda: sp.raw.with_cookies({"a": "b"}),
        lambda: sp.raw.with_timeout(httpx2.Timeout(1.0)),
    ):
        with pytest.raises(TypeError, match="uses the connections and the settings of its Client"):
            call()
    assert "origin" not in sp.http.headers
    with pytest.raises(TypeError, match="use the sync functions"):
        sp.raw.get_async_httpx_client()
    assert server.requests == []


def test_is_browser_header() -> None:
    assert is_browser_header("Origin")
    assert is_browser_header(b"origin")
    assert is_browser_header("SEC-FETCH-MODE")
    assert is_browser_header("sec-fetch-user")
    assert not is_browser_header("originator")
    assert not is_browser_header("sec-websocket-key")
    assert not is_browser_header("x-origin")


def test_request_for_another_origin_is_refused(sp: Client, server: TestServer) -> None:
    for url in (
        "http://example.com/v1/system/health",
        "https://sandpitd/v1/system/health",
        "http://sandpitd:8080/v1/system/health",
    ):
        with pytest.raises(RequestError, match="^the request is not for the daemon: use a path of the API$"):
            sp.http.get(url)
    assert server.requests == []
    for path in ("v1/system/health", "//example.com/v1", "http://sandpitd/v1/system/health"):
        with pytest.raises(ValueError, match="must start with one /"):
            sp.request("GET", path)
    assert server.requests == []


def test_token_is_not_shown(sp: Client, server: TestServer) -> None:
    for text in (repr(sp), str(sp), repr(sp.http._transport), repr(sp.raw)):  # type: ignore[attr-defined]
        assert "sandpit_test" not in text
    server.handler = lambda r: json_answer(401, {"code": "unauthenticated", "message": "the token is not valid"})
    with pytest.raises(SandpitError) as info:
        sp.health()
    assert "sandpit_test" not in error_text(info.value)


def test_header_value_is_not_in_an_error(sp: Client, server: TestServer) -> None:
    with pytest.raises((RequestError, httpx2.LocalProtocolError, ValueError)) as info:
        sp.request("GET", "/v1/system/health", headers={"X-Secret": "secret-value\r\nInjected: 1"})
    assert "secret-value" not in str(info.value)
    assert server.requests == []


def test_json_body_and_query(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: json_answer(200, [])
    assert sp.list_sandboxes(label=["team=a", "x=y z"]) == []
    r = server.requests[0]
    assert r.path == "/v1/sandboxes"
    assert r.query == "label=team%3Da&label=x%3Dy+z" or r.query == "label=team%3Da&label=x%3Dy%20z"
    server.handler = lambda r: json_answer(200, {"secret-field": 1})
    with pytest.raises(RequestError) as info:
        sp.put_secret("global", "n", "secret-value")
    assert "secret-value" not in error_text(info.value)
    body = server.requests[1].json()
    assert body == {"value": "secret-value"}
    assert server.requests[1].headers["content-type"] == "application/json"


def test_chunked_answer(sp: Client, server: TestServer) -> None:
    data = json.dumps({"status": "ok"}).encode()
    chunked = b"%x\r\n%s\r\n0\r\n\r\n" % (len(data), data)
    head = b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n"
    server.handler = lambda r: Raw(head + chunked)
    assert sp.health().status == "ok"


def test_many_open_files(server: TestServer) -> None:
    # A socket with a file descriptor of 1024 or more. select() cannot use
    # it, so the check of an idle connection must not use select().
    resource = pytest.importorskip("resource")
    soft, _ = resource.getrlimit(resource.RLIMIT_NOFILE)
    if soft != resource.RLIM_INFINITY and soft < 1200:
        pytest.skip("the limit of open files is too low")
    server.handler = lambda r: json_answer(200, {"status": "ok"})
    fds: list[int] = []
    try:
        while not fds or fds[-1] < 1100:
            fds.append(os.open(os.devnull, os.O_RDONLY))
        with Client(server.host, token="sandpit_test") as c:
            assert c.health().status == "ok"
            assert c.health().status == "ok"
    finally:
        for fd in fds:
            os.close(fd)
    assert len(server.requests) == 2


def test_token_that_is_not_ascii_is_refused(server: TestServer) -> None:
    with pytest.raises(ValueError) as info:
        DaemonTransport(parse_host(server.host), token="sandpit_s\u00e9cret")
    assert "cret" not in error_text(info.value)
    with pytest.raises(ValueError) as info:
        Client(server.host, token="sandpit_s\u00e9cret")
    assert "cret" not in error_text(info.value)
    assert server.requests == []


DOT_PARTS: list[Callable[[Client], Any]] = [
    lambda c: c.get_sandbox(".."),
    lambda c: c.get_sandbox("."),
    lambda c: c.get_sandbox(""),
    lambda c: c.remove_sandbox("."),
    lambda c: c.delete_secret("global", ".."),
    lambda c: c.delete_mcp_login("global", "."),
    lambda c: c.request("GET", "/v1/sandboxes/../system/info"),
    lambda c: c.request("GET", "/v1//system/info"),
    lambda c: c.stream("GET", "/v1/sandboxes/./x"),
]


@pytest.mark.parametrize("call", DOT_PARTS)
def test_dot_or_empty_path_part_is_refused(sp: Client, server: TestServer, call: Callable[[Client], Any]) -> None:
    with pytest.raises(ValueError, match="^a part of the request path is empty"):
        call(sp)
    assert server.requests == []


def test_dots_in_a_name_are_kept(sp: Client, server: TestServer) -> None:
    server.handler = lambda r: Answer(204)
    sp.delete_secret("global", "a.b")
    sp.delete_secret("global", "...")
    assert [r.path for r in server.requests] == ["/v1/secrets/global/a.b", "/v1/secrets/global/..."]


def test_time_with_no_time_zone_is_refused(sp: Client, server: TestServer) -> None:
    naive = datetime.datetime(2026, 1, 1)
    with pytest.raises(ValueError, match="^since must have a time zone"):
        sp.policy_log(since=naive)
    with pytest.raises(ValueError, match="^since must have a time zone"):
        sp.policy_log_ocsf(since=naive)
    with pytest.raises(ValueError, match="^until must have a time zone"):
        sp.policy_log_ocsf(until=naive)
    assert server.requests == []
    server.handler = lambda r: json_answer(200, [])
    assert sp.policy_log(since=naive.replace(tzinfo=datetime.UTC)) == []
    assert server.requests[0].query == "since=2026-01-01T00%3A00%3A00%2B00%3A00"
