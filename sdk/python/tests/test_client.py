"""封装层的离线单元测试（httpx.MockTransport）。"""

from __future__ import annotations

import asyncio
import json
from collections.abc import Callable
from uuid import UUID

import httpx
import pytest

from opengent import APIError, AsyncClient, Client, ErrorCodes, OperationError, Retry, Tokens, environment_id_applied
from opengent.models import (
    UNSET,
    CreateApiTokenRequest,
    CreateApiTokenRequestScopesItem,
    CreateInstanceRequest,
    InstanceEnvironmentIdStatus,
    ProjectUpdate,
    UpgradeInstanceRequest,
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


def test_stream_events_backoff_on_html_and_supports_closing(monkeypatch: pytest.MonkeyPatch) -> None:
    import contextlib
    import time as time_mod

    sleeps: list[float] = []
    monkeypatch.setattr(time_mod, "sleep", sleeps.append)
    calls = 0

    def handler(_r: httpx.Request) -> httpx.Response:
        nonlocal calls
        calls += 1
        if calls <= 3:
            return httpx.Response(200, text="<html>login</html>", headers={"Content-Type": "text/html"})
        return httpx.Response(
            200,
            text='id: 5\nevent: instance.updated\ndata: {"id":"ins_1"}\n\n',
            headers={"Content-Type": "text/event-stream"},
        )

    with contextlib.closing(client(handler).stream_events()) as stream:
        first = next(stream)
        assert first.id == "5"
    assert sleeps == [0.5, 1.0, 2.0]

    stream2 = client(handler).stream_events()
    assert next(stream2).id == "5"
    stream2.close()


def test_async_stream_events_backoff_and_aclosing(monkeypatch: pytest.MonkeyPatch) -> None:
    import contextlib

    sleeps: list[float] = []

    async def fake_sleep(d: float) -> None:
        sleeps.append(d)

    monkeypatch.setattr(asyncio, "sleep", fake_sleep)
    calls = 0

    def handler(_r: httpx.Request) -> httpx.Response:
        nonlocal calls
        calls += 1
        if calls <= 2:
            return httpx.Response(200, text=": connected\n\n", headers={"Content-Type": "text/event-stream"})
        return httpx.Response(
            200,
            text='id: 6\nevent: instance.updated\ndata: {"id":"ins_1"}\n\n',
            headers={"Content-Type": "text/event-stream"},
        )

    async def run() -> None:
        async with AsyncClient(
            base_url="https://og.test", api_key="k", tenant="acme", transport=httpx.MockTransport(handler)
        ) as c:
            async with contextlib.aclosing(c.stream_events()) as stream:
                first = await anext(stream)
                assert first.id == "6"
            stream2 = c.stream_events()
            assert (await anext(stream2)).id == "6"
            await stream2.aclose()

    asyncio.run(run())
    assert sleeps == [0.5, 1.0]


def test_stream_events_resets_backoff_on_mid_body_transport_error(monkeypatch: pytest.MonkeyPatch) -> None:
    import contextlib
    import time as time_mod

    sleeps: list[float] = []
    monkeypatch.setattr(time_mod, "sleep", sleeps.append)
    calls = 0

    class DroppingSyncStream(httpx.SyncByteStream):
        def __iter__(self):
            yield b'id: 1\nevent: instance.updated\ndata: {"id":"ins_1"}\n\n'
            raise httpx.ReadError("connection reset")

    def handler(_r: httpx.Request) -> httpx.Response:
        nonlocal calls
        calls += 1
        if calls <= 2:
            return httpx.Response(200, text=": connected\n\n", headers={"Content-Type": "text/event-stream"})
        if calls == 3:
            return httpx.Response(200, stream=DroppingSyncStream(), headers={"Content-Type": "text/event-stream"})
        return httpx.Response(
            200,
            text='id: 2\nevent: instance.updated\ndata: {"id":"ins_1"}\n\n',
            headers={"Content-Type": "text/event-stream"},
        )

    with contextlib.closing(client(handler).stream_events()) as stream:
        assert next(stream).id == "1"
        assert next(stream).id == "2"
    assert sleeps == [0.5, 1.0, 0.5]


def test_async_stream_events_resets_backoff_on_mid_body_transport_error(monkeypatch: pytest.MonkeyPatch) -> None:
    import contextlib

    sleeps: list[float] = []

    async def fake_sleep(d: float) -> None:
        sleeps.append(d)

    monkeypatch.setattr(asyncio, "sleep", fake_sleep)
    calls = 0

    class DroppingAsyncStream(httpx.AsyncByteStream):
        async def __aiter__(self):
            yield b'id: 1\nevent: instance.updated\ndata: {"id":"ins_1"}\n\n'
            raise httpx.ReadError("connection reset")

    def handler(_r: httpx.Request) -> httpx.Response:
        nonlocal calls
        calls += 1
        if calls <= 2:
            return httpx.Response(200, text=": connected\n\n", headers={"Content-Type": "text/event-stream"})
        if calls == 3:
            return httpx.Response(200, stream=DroppingAsyncStream(), headers={"Content-Type": "text/event-stream"})
        return httpx.Response(
            200,
            text='id: 2\nevent: instance.updated\ndata: {"id":"ins_1"}\n\n',
            headers={"Content-Type": "text/event-stream"},
        )

    async def run() -> None:
        async with (
            AsyncClient(
                base_url="https://og.test", api_key="k", tenant="acme", transport=httpx.MockTransport(handler)
            ) as c,
            contextlib.aclosing(c.stream_events()) as stream,
        ):
            assert (await anext(stream)).id == "1"
            assert (await anext(stream)).id == "2"

    asyncio.run(run())
    assert sleeps == [0.5, 1.0, 0.5]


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


def test_instance_n_minus_one_compatibility() -> None:
    legacy = instance()
    legacy.pop("environment_id")
    legacy.pop("environment_id_status")
    legacy.pop("environment_id_pending")
    applied = instance() | {
        "environment_id_status": "applied",
        "environment_id_pending": False,
    }
    mode = {"applied": False}

    def handler(r: httpx.Request) -> httpx.Response:
        inst = applied if mode["applied"] else legacy
        if r.method == "GET" and r.url.path == "/api/v1/instances":
            return httpx.Response(200, json={"items": [inst]})
        if r.method == "GET" and r.url.path == "/api/v1/instances/ins_1":
            return httpx.Response(200, json=inst)
        if r.method == "POST" and r.url.path == "/api/v1/instances/ins_1:wake":
            return httpx.Response(202, json={"instance": inst, "operation": operation("pending")})
        if r.method == "POST" and r.url.path == "/api/v1/instances/ins_1:upgrade":
            return httpx.Response(202, json={"instance": inst, "operation": operation("pending")})
        raise AssertionError(f"unexpected {r.method} {r.url.path}")

    c = client(handler)
    got = c.instances.get("ins_1")
    assert got.environment_id is UNSET
    assert got.environment_id_status is UNSET
    assert got.environment_id_pending is UNSET
    assert environment_id_applied(got) is False
    assert environment_id_applied(c.instances.list().items[0]) is False
    assert environment_id_applied(c.instances.wake("ins_1").instance) is False
    upgraded = c.instances.upgrade("ins_1", body=UpgradeInstanceRequest(runtime_version_id="rtv_2"))
    assert environment_id_applied(upgraded.instance) is False

    mode["applied"] = True
    got_applied = c.instances.get("ins_1")
    assert got_applied.environment_id == UUID("ea59a095-3a71-56f1-bba3-3f5fb120672c")
    assert got_applied.environment_id_status == InstanceEnvironmentIdStatus.APPLIED
    assert got_applied.environment_id_pending is False
    assert environment_id_applied(got_applied) is True


def test_reset_model_route_group_cooldown_request_rejects_unknown_keys() -> None:
    import json

    from opengent.models import ResetModelRouteGroupCooldownRequest

    with pytest.raises(ValueError, match="providre_id"):
        ResetModelRouteGroupCooldownRequest.from_dict({"providre_id": "mgw_unintended"})

    with pytest.raises(ValueError, match="providre_id"):
        ResetModelRouteGroupCooldownRequest.from_dict(
            {"expected_revision_id": "mrr_1", "providre_id": "mgw_unintended"}
        )

    captured: list[dict[str, object]] = []

    def handler(r: httpx.Request) -> httpx.Response:
        assert r.method == "POST"
        assert r.url.path == "/api/v1/model-route-groups/mrg_1:reset-cooldown"
        captured.append(json.loads(r.content.decode()))
        return httpx.Response(
            200,
            json={
                "route_group_id": "mrg_1",
                "revision_id": "mrr_1",
                "cleared_cooldowns": 1,
                "cleared_sunk": 0,
                "cleared_slow_starts": 0,
                "drain_reset": False,
                "reset_at": "2026-12-05T12:00:00Z",
            },
        )

    body = ResetModelRouteGroupCooldownRequest.from_dict({"expected_revision_id": "mrr_1", "member_id": "mrm_1"})
    resp = client(handler).model_route_groups.reset_cooldown("mrg_1", body=body)
    assert resp.cleared_cooldowns == 1
    assert captured == [{"expected_revision_id": "mrr_1", "member_id": "mrm_1"}]

    resp_empty = client(handler).model_route_groups.reset_cooldown("mrg_1")
    assert resp_empty.cleared_cooldowns == 1
    assert captured[-1] == {}

    async def run_async() -> None:
        async with AsyncClient(
            base_url="https://og.test", api_key="k", tenant="acme", transport=httpx.MockTransport(handler)
        ) as ac:
            aresp = await ac.model_route_groups.reset_cooldown("mrg_1")
            assert aresp.cleared_cooldowns == 1

    asyncio.run(run_async())
    assert captured[-1] == {}


def test_mcp_gateway_patch_models_preserve_unset_fields() -> None:
    from opengent.models import (
        UNSET,
        AgentKind,
        CreateGatewayMcpServerRequest,
        CreateMcpServerRequest,
        CreateMcpServerRequestKind,
        CreateMcpServerRequestScope,
        McpRemote,
        McpRemoteTransport,
        UpdateGatewayMcpServerRequest,
        UpdateMcpServerConfigRequest,
        UpdateMcpServerRequest,
    )

    pos_remote = McpRemote("https://mcp.example.com/sse", McpRemoteTransport.SSE, []).to_dict()
    assert pos_remote == {"url": "https://mcp.example.com/sse", "transport": "sse", "headers": []}
    pos_update = UpdateMcpServerRequest(UNSET, UNSET, UNSET, [AgentKind.CODEX]).to_dict()
    assert pos_update == {"applicable_agents": ["codex"]}
    pos_create = CreateMcpServerRequest(
        CreateMcpServerRequestScope.TENANT,
        "legacy-pos",
        CreateMcpServerRequestKind.REMOTE,
        UNSET,
        "desc",
        UNSET,
        McpRemote("https://mcp.example.com/mcp", McpRemoteTransport.STREAMABLE_HTTP),
    ).to_dict()
    assert pos_create["description"] == "desc"
    assert "delivery_mode" not in pos_create
    with pytest.raises(ValueError, match="gateway"):
        CreateMcpServerRequest.from_dict(
            {
                "scope": "tenant",
                "name": "reject-gw",
                "kind": "remote",
                "delivery_mode": "gateway",
                "remote": {"url": "https://mcp.example.com/mcp", "transport": "streamable_http"},
            }
        )

    create_gw = CreateGatewayMcpServerRequest.from_dict(
        {
            "scope": "tenant",
            "name": "linear",
            "remote": {"url": "https://mcp.linear.app/mcp", "transport": "streamable_http"},
        }
    ).to_dict()
    assert "headers" not in create_gw["remote"]

    patch_gw_omitted = UpdateGatewayMcpServerRequest.from_dict(
        {"remote": {"url": "https://mcp.linear.app/mcp", "transport": "streamable_http"}}
    ).to_dict()
    assert "applicable_agents" not in patch_gw_omitted
    assert "headers" not in patch_gw_omitted["remote"]

    patch_gw_empty = UpdateGatewayMcpServerRequest.from_dict(
        {
            "remote": {"url": "https://mcp.linear.app/mcp", "transport": "streamable_http"},
            "applicable_agents": [],
        }
    ).to_dict()
    assert patch_gw_empty["applicable_agents"] == []

    patch_legacy = UpdateMcpServerRequest.from_dict(
        {
            "description": "updated",
            "expected_config_version": 2,
            "remote": {"url": "https://mcp.linear.app/mcp", "transport": "streamable_http"},
        }
    ).to_dict()
    assert "applicable_agents" not in patch_legacy
    assert "delivery_mode" not in patch_legacy
    assert "headers" not in patch_legacy["remote"]
    assert patch_legacy["expected_config_version"] == 2

    patch_cfg = UpdateMcpServerConfigRequest.from_dict(
        {
            "expected_config_version": 3,
            "remote": {"url": "https://mcp.linear.app/mcp", "transport": "streamable_http"},
        }
    ).to_dict()
    assert patch_cfg["expected_config_version"] == 3
    assert "applicable_agents" not in patch_cfg
    assert "delivery_mode" not in patch_cfg
    assert "headers" not in patch_cfg["remote"]

    with pytest.raises(ValueError, match="gateway"):
        UpdateMcpServerRequest.from_dict(
            {
                "delivery_mode": "gateway",
                "remote": {"url": "https://mcp.linear.app/mcp", "transport": "streamable_http"},
            }
        )
    with pytest.raises(ValueError, match="gateway"):
        UpdateMcpServerConfigRequest.from_dict(
            {
                "expected_config_version": 3,
                "delivery_mode": "gateway",
                "remote": {"url": "https://mcp.linear.app/mcp", "transport": "streamable_http"},
            }
        )


def test_raw_client_exposes_configured_httpx() -> None:
    seen: list[tuple[str, str, str, bytes]] = []

    def handler(r: httpx.Request) -> httpx.Response:
        seen.append((r.method, r.url.path, r.headers.get("Authorization", ""), r.content))
        return httpx.Response(201, json={"ok": True})

    c = client(handler)
    assert isinstance(c.raw, httpx.Client)
    resp = c.raw.post("/skills/sk_1/versions", content=b"zipbytes", headers={"Content-Type": "application/zip"})
    assert resp.status_code == 201
    assert seen == [("POST", "/api/v1/skills/sk_1/versions", "Bearer ogsa_test", b"zipbytes")]

    async def run_async() -> None:
        async with AsyncClient(
            "https://og.test", api_key="k", tenant="acme", transport=httpx.MockTransport(handler)
        ) as ac:
            assert isinstance(ac.raw, httpx.AsyncClient)
            aresp = await ac.raw.put(
                "/agents/codex/versions/1.0.0/artifacts/linux-x64",
                content=b"gz",
                headers={"Content-Type": "application/gzip"},
            )
            assert aresp.status_code == 201

    asyncio.run(run_async())
    assert seen[-1] == ("PUT", "/api/v1/agents/codex/versions/1.0.0/artifacts/linux-x64", "Bearer k", b"gz")


def test_model_codec_nullable_wire_names_maps_and_enums() -> None:
    import datetime

    from opengent.models import (
        AgentPackagesBinary,
        ModelRouteAffinityMode,
        SnapshotFormatVersion,
        SyncBackendCostsRequest,
        TenantUpdate,
    )

    assert ModelRouteAffinityMode.OFF == "off"
    assert str(ModelRouteAffinityMode.OFF) == "off"
    assert SnapshotFormatVersion.VALUE_2 == 2

    upd = TenantUpdate.from_dict({"default_custom_image_id": None, "maintenance_window": None})
    assert upd.default_custom_image_id is None
    assert upd.maintenance_window is None
    assert upd.name is UNSET
    assert upd.to_dict() == {"default_custom_image_id": None, "maintenance_window": None}
    assert TenantUpdate.from_dict({}).to_dict() == {}

    sync_req = SyncBackendCostsRequest.from_dict({"from": "2026-12-01", "to": "2026-12-07"})
    assert sync_req.from_ == datetime.date(2026, 12, 1)
    assert sync_req.to_dict() == {"from": "2026-12-01", "to": "2026-12-07"}

    bins = AgentPackagesBinary.from_dict(
        {"linux-x64": {"url": "https://cdn.example/a.tgz", "sha256": "abc", "command": "codex"}}
    )
    assert bins.additional_keys == ["linux-x64"]
    assert "linux-x64" in bins
    assert bins["linux-x64"].url == "https://cdn.example/a.tgz"
    assert bins.to_dict() == {"linux-x64": {"url": "https://cdn.example/a.tgz", "sha256": "abc", "command": "codex"}}


def test_query_header_cookie_and_path_encoding() -> None:
    from opengent.models import ListInstancesScope, ListInstancesStateItem

    seen: list[httpx.Request] = []

    def handler(r: httpx.Request) -> httpx.Response:
        seen.append(r)
        if r.url.path == "/api/v1/instances":
            return httpx.Response(200, json={"items": []})
        if r.url.path == "/api/v1/auth/logout":
            return httpx.Response(204)
        return httpx.Response(200, json=instance())

    c = client(handler)
    c.instances.list(
        scope=ListInstancesScope.TENANT,
        state=[ListInstancesStateItem.RUNNING, ListInstancesStateItem.PENDING],
    )
    assert seen[-1].url.params.get("scope") == "tenant"
    assert seen[-1].url.params.get_list("state") == ["running", "pending"]
    assert "page_token" not in seen[-1].url.params

    c.auth.logout(field_host_og_refresh="rt_cookie")
    assert seen[-1].headers.get("Cookie") == "__Host-og_refresh=rt_cookie"
    assert json.loads(seen[-1].content.decode()) == {}

    c.instances.get("ins/with space")
    assert seen[-1].url.raw_path == b"/api/v1/instances/ins%2Fwith%20space"


def test_transient_refresh_failure_preserves_access_token() -> None:
    def handler(r: httpx.Request) -> httpx.Response:
        if r.url.path == "/api/v1/auth/refresh":
            return httpx.Response(503, json={"error": {"code": "UNAVAILABLE", "message": "rolling restart"}})
        return httpx.Response(401, json={"error": {"code": "UNAUTHENTICATED", "message": "expired"}})

    c = Client(
        "https://og.test",
        access_token="keep-me",
        refresh_token="rt",
        transport=httpx.MockTransport(handler),
    )
    with pytest.raises(APIError):
        c.projects.list()
    assert c._state.access_token == "keep-me"
    c.close()


def test_binary_upload_helpers_sync_and_async(tmp_path: object) -> None:
    from pathlib import Path

    assert isinstance(tmp_path, Path)
    seen: list[httpx.Request] = []

    def handler(r: httpx.Request) -> httpx.Response:
        seen.append(r)
        if r.url.path == "/api/v1/skills/skl_1/versions":
            return httpx.Response(
                201,
                json={
                    "id": "skv_1",
                    "version": 1,
                    "source": {"type": "upload"},
                    "git_commit": "",
                    "sha256": "a" * 64,
                    "size_bytes": len(r.content),
                    "created_by": "usr_1",
                    "created_at": "2026-12-12T00:00:00Z",
                },
            )
        if r.url.path == "/api/v1/agent-plugins/plg_1/versions":
            return httpx.Response(
                201,
                json={
                    "id": "plv_1",
                    "version": 1,
                    "source": {"type": "upload"},
                    "git_commit": "",
                    "sha256": "b" * 64,
                    "size_bytes": len(r.content),
                    "manifest": {
                        "name": "demo",
                        "version": "1.0.0",
                        "description": "",
                        "commands": [],
                        "agents": [],
                        "skills": [],
                        "hooks": [],
                        "mcp_servers": [],
                        "apps": [],
                        "env": [],
                        "domains": [],
                    },
                    "approved": False,
                    "created_by": "usr_1",
                    "created_at": "2026-12-12T00:00:00Z",
                },
            )
        if r.url.path == "/api/v1/agents/claude-code/versions/1.0.0/artifacts/linux-x64":
            return httpx.Response(
                200,
                json={
                    "platform": "linux-x64",
                    "status": "ready",
                    "source": "upload",
                    "sha256": "c" * 64,
                    "size_bytes": len(r.content),
                    "error": "",
                    "updated_at": "2026-12-12T00:00:00Z",
                },
            )
        if r.url.path == "/api/v1/skills:probe":
            return httpx.Response(200, json={"source": {"type": "zip"}, "candidates": [], "truncated": False})
        if r.url.path == "/api/v1/skills:import":
            return httpx.Response(200, json={"items": []})
        return httpx.Response(404, json={"error": {"code": "NOT_FOUND", "message": "not found"}})

    zip_file = tmp_path / "pkg.zip"
    zip_file.write_bytes(b"PK\x03\x04demo")

    c = client(handler)
    sv = c.upload_skill_version("skl_1", zip_file, idempotency_key="k-skl")
    assert sv.id == "skv_1"
    assert seen[-1].headers["content-type"] == "application/zip"
    assert seen[-1].headers["idempotency-key"] == "k-skl"
    assert seen[-1].content == b"PK\x03\x04demo"

    pv = c.upload_agent_plugin_version("plg_1", b"zip-bytes")
    assert pv.id == "plv_1"
    assert seen[-1].headers["content-type"] == "application/zip"

    art = c.upload_agent_artifact("claude-code", "1.0.0", "linux-x64", b"gz-bytes")
    assert art.status.value == "ready"
    assert seen[-1].method == "PUT"
    assert seen[-1].headers["content-type"] == "application/gzip"

    probe = c.probe_skill_zip(b"zip-probe", scope="tenant")
    assert probe.candidates == []
    assert seen[-1].url.params.get("scope") == "tenant"

    imp = c.batch_import_skills_zip(b"zip-imp", {"scope": "tenant", "items": []})
    assert imp.items == []
    assert seen[-1].headers["content-type"].startswith("multipart/form-data;")
    assert b'"scope":"tenant"' in seen[-1].content
    c.close()

    async def run_async() -> None:
        async with AsyncClient(
            "https://og.test", api_key="k", tenant="t", transport=httpx.MockTransport(handler)
        ) as ac:
            sv2 = await ac.upload_skill_version("skl_1", b"async-zip")
            assert sv2.id == "skv_1"
            art2 = await ac.upload_agent_artifact("claude-code", "1.0.0", "linux-x64", b"async-gz")
            assert art2.status.value == "ready"
            imp2 = await ac.batch_import_skills_zip(b"async-imp", {"scope": "tenant", "items": []})
            assert imp2.items == []

    asyncio.run(run_async())


def test_public_operation_401_does_not_refresh_or_replay() -> None:
    calls: list[str] = []

    def handler(r: httpx.Request) -> httpx.Response:
        calls.append(r.url.path)
        if r.url.path == "/api/v1/auth/login":
            return err(401, "INVALID_CREDENTIALS")
        if r.url.path == "/api/v1/auth/refresh":
            return httpx.Response(200, json={"access_token": "at-2", "refresh_token": "rt-2"})
        return httpx.Response(200, json={"items": []})

    c = client(handler, api_key=None, access_token="at-1", refresh_token="rt-1")
    with pytest.raises(APIError) as e:
        c.login("a@b.c", "wrong")
    assert e.value.status == 401 and e.value.code == "INVALID_CREDENTIALS"
    assert calls == ["/api/v1/auth/login"]
    c.close()

    calls.clear()

    async def run_async() -> None:
        async with AsyncClient(
            "https://og.test",
            access_token="at-1",
            refresh_token="rt-1",
            retry=FAST,
            transport=httpx.MockTransport(handler),
        ) as ac:
            with pytest.raises(APIError) as ae:
                await ac.login("a@b.c", "wrong")
            assert ae.value.status == 401

    asyncio.run(run_async())
    assert calls == ["/api/v1/auth/login"]


def test_rejected_and_malformed_refresh_behavior() -> None:
    refresh_calls = 0

    def reject_handler(r: httpx.Request) -> httpx.Response:
        nonlocal refresh_calls
        if r.url.path == "/api/v1/auth/refresh":
            refresh_calls += 1
            return err(401, "UNAUTHENTICATED")
        return err(401, "UNAUTHENTICATED")

    c = client(reject_handler, api_key=None, access_token="at-1", refresh_token="rt-1")
    with pytest.raises(APIError):
        c.projects.list()
    assert c._state.access_token is None
    assert c._state.refresh_token is None
    with pytest.raises(APIError):
        c.projects.list()
    assert refresh_calls == 1
    c.close()

    def malformed_handler(r: httpx.Request) -> httpx.Response:
        if r.url.path == "/api/v1/auth/refresh":
            return httpx.Response(200, text="<html>bad gateway</html>")
        return err(401, "UNAUTHENTICATED")

    c2 = client(malformed_handler, api_key=None, access_token="at-1", refresh_token="rt-1")
    with pytest.raises(APIError) as e2:
        c2.projects.list()
    assert e2.value.status == 401
    assert c2._state.access_token == "at-1"
    assert c2._state.refresh_token == "rt-1"
    c2.close()

    async def run_async_concurrent() -> None:
        async_refreshes = 0

        def async_reject_handler(r: httpx.Request) -> httpx.Response:
            nonlocal async_refreshes
            if r.url.path == "/api/v1/auth/refresh":
                async_refreshes += 1
                return err(403, "PERMISSION_DENIED")
            return err(401, "UNAUTHENTICATED")

        async with AsyncClient(
            "https://og.test",
            access_token="at-1",
            refresh_token="rt-1",
            retry=FAST,
            transport=httpx.MockTransport(async_reject_handler),
        ) as ac:
            results = await asyncio.gather(
                ac.projects.list(),
                ac.projects.list(),
                return_exceptions=True,
            )
            assert all(isinstance(r, APIError) and r.status == 401 for r in results)
            assert ac._state.access_token is None
            assert ac._state.refresh_token is None
            assert async_refreshes == 1

    asyncio.run(run_async_concurrent())
