"""封装层的离线单元测试（httpx.MockTransport）。"""

from __future__ import annotations

import asyncio
import json
from collections.abc import Callable

import httpx
import pytest

from opengent import APIError, AsyncClient, Client, ErrorCodes, OperationError, Retry, Tokens
from opengent.models import (
    UNSET,
    CreateApiTokenRequest,
    CreateApiTokenRequestScopesItem,
    CreateInstanceRequest,
    ProjectUpdate,
)

FAST = Retry(attempts=3, base_delay=0.001, max_delay=0.002)
Handler = Callable[[httpx.Request], httpx.Response]


def client(handler: Handler, **kw) -> Client:
    kw.setdefault("api_key", "ogsa_test")
    kw.setdefault("tenant", "acme")
    return Client("https://og.test", retry=FAST, transport=httpx.MockTransport(handler), **kw)


def err(status: int, code: str, **extra) -> httpx.Response:
    return httpx.Response(status, json={"error": {"code": code, "message": "x", **extra}})


def accepted() -> httpx.Response:
    return httpx.Response(202, json={"instance": instance(), "operation": operation("pending")})


def instance() -> dict:
    return {
        "id": "ins_1",
        "name": "dev",
        "project_id": "prj_1",
        "owner_id": "usr_1",
        "state": "pending",
        "desired_state": "running",
        "instance_class": "standard-2c4g",
        "environment_id": "ea59a095-3a71-56f1-bba3-3f5fb120672c",
        "environment_id_status": "confirming",
        "environment_id_pending": True,
        "runtime_version_id": "rtv_1",
        "pinned": False,
        "status_reason": "",
        "status_message": "",
        "resources": {"cpu_millis": 2000, "memory_bytes": 1, "disk_bytes": 1},
        "created_at": "2026-10-19T00:00:00Z",
        "updated_at": "2026-10-19T00:00:00Z",
    }


def operation(status: str) -> dict:
    return {
        "id": "op_1",
        "instance_id": "ins_1",
        "type": "create",
        "status": status,
        "error_code": "NO_CAPACITY" if status == "failed" else "",
        "error_message": "no node" if status == "failed" else "",
        "created_at": "2026-10-19T00:00:00Z",
    }


def test_headers_and_resources() -> None:
    def handler(r: httpx.Request) -> httpx.Response:
        assert r.url.path == "/api/v1/projects"
        assert r.headers["Authorization"] == "Bearer ogsa_test"
        assert r.headers["X-OpenGent-Tenant"] == "acme"
        assert r.headers["User-Agent"].startswith("opengent-sdk-python/")
        return httpx.Response(200, json={"items": []})

    c = client(handler)
    assert c.projects.list().items == []


def test_env_defaults(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.setenv("OPENGENT_BASE_URL", "https://env.test/")
    monkeypatch.setenv("OPENGENT_API_KEY", "ogt_env")
    monkeypatch.setenv("OPENGENT_TENANT", "env-tenant")
    seen: dict[str, str] = {}

    def handler(r: httpx.Request) -> httpx.Response:
        url = f"{r.url.scheme}://{r.url.host}{r.url.path}"
        seen.update(url=url, auth=r.headers["Authorization"], tenant=r.headers["X-OpenGent-Tenant"])
        return httpx.Response(200, json={"items": []})

    Client(transport=httpx.MockTransport(handler)).projects.list()
    assert seen == {"url": "https://env.test/api/v1/projects", "auth": "Bearer ogt_env", "tenant": "env-tenant"}
    monkeypatch.delenv("OPENGENT_BASE_URL")
    with pytest.raises(ValueError):
        Client()


def test_api_error() -> None:
    c = client(lambda r: err(422, "QUOTA_EXCEEDED", details={"limit": 2}, request_id="req-1"))
    with pytest.raises(APIError) as e:
        c.instances.create(body=CreateInstanceRequest(name="dev", project_id="prj_1"))
    assert (e.value.status, e.value.code, e.value.details, e.value.request_id) == (
        422,
        ErrorCodes.QUOTA_EXCEEDED,
        {"limit": 2},
        "req-1",
    )


def test_retry_reuses_idempotency_key() -> None:
    keys: list[str] = []

    def handler(r: httpx.Request) -> httpx.Response:
        keys.append(r.headers.get("Idempotency-Key", ""))
        return err(503, "UNAVAILABLE") if len(keys) < 3 else accepted()

    out = client(handler).instances.create(body=CreateInstanceRequest(name="dev", project_id="prj_1"))
    assert out.operation.id == "op_1"
    assert len(keys) == 3 and keys[0] and len(set(keys)) == 1


def test_no_retry_without_idempotency() -> None:
    calls = []

    def handler(r: httpx.Request) -> httpx.Response:
        calls.append(r)
        return err(503, "UNAVAILABLE")

    with pytest.raises(APIError):
        client(handler, auto_idempotency=False).instances.create(
            body=CreateInstanceRequest(name="dev", project_id="prj_1")
        )
    assert len(calls) == 1


def test_one_time_credential_writes_are_not_retried() -> None:
    # 服务端不重放返回一次性凭据的接口：不加幂等键，即使调用方显式提供也不重试（与 Go、TypeScript SDK 相同）。
    calls: list[httpx.Request] = []

    def handler(r: httpx.Request) -> httpx.Response:
        calls.append(r)
        return err(503, "UNAVAILABLE")

    c = client(handler)
    body = CreateApiTokenRequest(name="ci", scopes=[CreateApiTokenRequestScopesItem.READ], expires_in_days=30)
    with pytest.raises(APIError):
        c.me.create_my_api_token(body=body)
    assert len(calls) == 1 and "Idempotency-Key" not in calls[0].headers

    c._http.post("/me/api-tokens", json=body.to_dict(), headers={"Idempotency-Key": "k"})
    assert len(calls) == 2


def test_declared_patch_and_delete_get_a_key_and_are_retried() -> None:
    calls: list[httpx.Request] = []

    def handler(r: httpx.Request) -> httpx.Response:
        calls.append(r)
        return err(503, "UNAVAILABLE")

    c = client(handler)
    with pytest.raises(APIError):
        c.projects.update("prj_1", body=ProjectUpdate(name="x"))
    with pytest.raises(APIError):
        c.projects.delete("prj_1")
    assert [(r.method, "Idempotency-Key" in r.headers) for r in calls] == [("PATCH", True)] * 3 + [("DELETE", True)] * 3


def test_unauthenticated_login_is_not_retried(monkeypatch: pytest.MonkeyPatch) -> None:
    monkeypatch.delenv("OPENGENT_API_KEY", raising=False)
    calls: list[httpx.Request] = []

    def handler(r: httpx.Request) -> httpx.Response:
        calls.append(r)
        return err(503, "INTERNAL")

    c = Client("https://og.test", retry=FAST, transport=httpx.MockTransport(handler))
    with pytest.raises(APIError):
        c.login("a@b.c", "p")
    assert len(calls) == 1 and "Idempotency-Key" not in calls[0].headers


def test_refresh_on_401() -> None:
    saved: list[Tokens] = []

    def handler(r: httpx.Request) -> httpx.Response:
        if r.url.path == "/api/v1/auth/refresh":
            if json.loads(r.content)["refresh_token"] != "rt-1":
                return err(401, "UNAUTHENTICATED")
            return httpx.Response(200, json={"access_token": "at-2", "refresh_token": "rt-2"})
        if r.headers.get("Authorization") == "Bearer at-2":
            return httpx.Response(200, json={"items": []})
        return err(401, "UNAUTHENTICATED")

    c = client(handler, api_key=None, access_token="at-1", refresh_token="rt-1", on_tokens=saved.append)
    assert c.projects.list().items == []
    assert saved == [Tokens("at-2", "rt-2")]


def test_paginate() -> None:
    class Page:
        def __init__(self, items: list[str], token: str | None) -> None:
            self.items, self.next_page_token = items, token

    pages = {UNSET: Page(["a", "b"], "t2"), "t2": Page(["c"], None)}
    c = client(lambda r: httpx.Response(200))
    assert list(c.paginate(lambda token: pages[token])) == ["a", "b", "c"]


def test_wait_for_operation_failure() -> None:
    n = []

    def handler(r: httpx.Request) -> httpx.Response:
        n.append(r)
        return httpx.Response(200, json=operation("running" if len(n) < 2 else "failed"))

    with pytest.raises(OperationError) as e:
        client(handler).wait_for_operation("op_1", interval=0.001)
    assert e.value.code == "NO_CAPACITY"


def test_stream_events_reconnects() -> None:
    last_ids: list[str | None] = []

    def handler(r: httpx.Request) -> httpx.Response:
        last_ids.append(r.headers.get("Last-Event-ID"))
        body = (
            ': ping\n\nid: 1\nevent: instance.updated\ndata: {"id":"ins_1"}\n\n'
            if len(last_ids) == 1
            else 'id: 2\nevent: operation.updated\ndata: {"id":"op_1"}\n\n'
        )
        return httpx.Response(200, text=body, headers={"Content-Type": "text/event-stream"})

    got = []
    for e in client(handler).stream_events(max_retry_delay=0.001):
        got.append((e.type, e.id, e.data["id"]))
        if len(got) == 2:
            break
    assert got == [("instance.updated", "1", "ins_1"), ("operation.updated", "2", "op_1")]
    assert last_ids[:2] == [None, "1"]


def test_stream_events_stops_on_auth_error() -> None:
    with pytest.raises(APIError) as e:
        next(client(lambda r: err(403, "PERMISSION_DENIED")).stream_events())
    assert e.value.code == ErrorCodes.PERMISSION_DENIED


def test_async_client() -> None:
    keys: list[str] = []

    def handler(r: httpx.Request) -> httpx.Response:
        assert r.headers["X-OpenGent-Tenant"] == "acme"
        keys.append(r.headers.get("Idempotency-Key", ""))
        return err(502, "UNAVAILABLE") if len(keys) < 2 else accepted()

    async def run() -> None:
        async with AsyncClient(
            "https://og.test", api_key="k", tenant="acme", retry=FAST, transport=httpx.MockTransport(handler)
        ) as c:
            out = await c.instances.create(body=CreateInstanceRequest(name="dev", project_id="prj_1"))
            assert out.instance.id == "ins_1"

    asyncio.run(run())
    assert len(keys) == 2 and keys[0] == keys[1] != ""
