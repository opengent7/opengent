"""OpenGent 平台客户端（AGENTS.md §7）：同步 ``Client`` 与异步 ``AsyncClient``。"""

from __future__ import annotations

import asyncio
import os
import time
from collections.abc import AsyncGenerator, AsyncIterator, Awaitable, Callable, Generator, Iterator
from typing import Any

import httpx

from ._errors import APIError, OperationError
from ._gen.client import Client as _GenClient
from ._gen.models.instance import Instance
from ._gen.models.instance_environment_id_status import InstanceEnvironmentIdStatus
from ._gen.models.login_request import LoginRequest
from ._gen.models.login_request_refresh_token_delivery import LoginRequestRefreshTokenDelivery
from ._gen.models.operation import Operation
from ._gen.types import UNSET
from ._resources import _AsyncResources, _Resources
from ._sse import Event, SSEParser
from ._transport import API_PREFIX, AsyncTransport, Retry, SyncTransport, Tokens, _State


def _is_event_stream(response: httpx.Response) -> bool:
    ct = response.headers.get("content-type", "")
    return ct.split(";", 1)[0].strip().lower() == "text/event-stream"


def environment_id_applied(instance: Instance) -> bool:
    """报告实例是否已确认采用平台分配的 environment_id（兼容省略新字段的旧服务端响应）。"""
    return (
        instance.environment_id is not UNSET
        and instance.environment_id_status == InstanceEnvironmentIdStatus.APPLIED
        and instance.environment_id_pending is False
    )


def _state(
    base_url: str | None,
    api_key: str | None,
    access_token: str | None,
    refresh_token: str | None,
    tenant: str | None,
    retry: Retry | None,
    auto_idempotency: bool,
    on_tokens: Callable[[Tokens], None] | None,
) -> tuple[str, _State]:
    base = (base_url or os.environ.get("OPENGENT_BASE_URL") or "").rstrip("/")
    if not base:
        raise ValueError("OpenGent base_url is required (argument base_url or OPENGENT_BASE_URL)")
    key = api_key or os.environ.get("OPENGENT_API_KEY") or None
    return base, _State(
        access_token=access_token or key,
        refresh_token=refresh_token,
        tenant=tenant or os.environ.get("OPENGENT_TENANT") or None,
        api_key=bool(api_key),
        refresh_url=f"{base}{API_PREFIX}/auth/refresh",
        auto_idempotency=auto_idempotency,
        retry=retry or Retry(),
        on_tokens=on_tokens,
    )


def _next_token(page: Any) -> str | None:
    token = getattr(page, "next_page_token", None)
    return token if isinstance(token, str) and token else None


def _operation_result(op: Operation, operation_id: str) -> Operation | None:
    status = str(getattr(op.status, "value", op.status))
    if status == "succeeded":
        return op
    if status == "failed":
        raise OperationError(operation_id, op.error_code or "OPERATION_FAILED", op.error_message or "operation failed")
    return None


def _login_body(email: str, password: str) -> LoginRequest:
    return LoginRequest(
        email=email,
        password=password,
        device="opengent-sdk-python",
        refresh_token_delivery=LoginRequestRefreshTokenDelivery.BODY,
    )


def _raise_for(response: httpx.Response) -> None:
    if not 200 <= response.status_code < 300:
        raise APIError.from_response(response.status_code, response.headers, response.read())


class Client(_Resources):
    """同步客户端，可在多线程中共用。未提供的参数读取 OPENGENT_BASE_URL、OPENGENT_API_KEY、OPENGENT_TENANT。

    资源命名空间取 OpenAPI 的 tag，方法名取 operationId 去掉资源名词：``client.instances.create(body=...)``。
    方法返回成功响应体，非 2xx 抛出 ``APIError``。
    """

    def __init__(
        self,
        base_url: str | None = None,
        *,
        api_key: str | None = None,
        access_token: str | None = None,
        refresh_token: str | None = None,
        tenant: str | None = None,
        timeout: float = 60.0,
        retry: Retry | None = None,
        auto_idempotency: bool = True,
        on_tokens: Callable[[Tokens], None] | None = None,
        transport: httpx.BaseTransport | None = None,
    ) -> None:
        base, self._state = _state(
            base_url, api_key, access_token, refresh_token, tenant, retry, auto_idempotency, on_tokens
        )
        self._http = httpx.Client(
            base_url=base + API_PREFIX,
            timeout=timeout,
            transport=SyncTransport(self._state, transport or httpx.HTTPTransport()),
        )
        self._raw = _GenClient(base_url=base + API_PREFIX)
        self._raw.set_httpx_client(self._http)
        super().__init__()

    def _tenant_value(self) -> str:
        return self._state.tenant or ""

    @property
    def raw(self) -> _GenClient:
        """生成层客户端（已带认证、租户与重试），配合 ``opengent._gen.api`` 中的函数使用。"""
        return self._raw

    def set_tenant(self, tenant: str | None) -> None:
        self._state.tenant = tenant

    def set_tokens(self, tokens: Tokens) -> None:
        self._state.set_tokens(tokens)

    def login(self, email: str, password: str) -> Tokens:
        """以邮箱与密码登录，令牌保存在客户端中（Refresh Token 以响应体下发）。"""
        res = self.auth.login(body=_login_body(email, password))
        refresh = res.refresh_token if isinstance(res.refresh_token, str) else None
        tokens = Tokens(res.access_token, refresh)
        self.set_tokens(tokens)
        return tokens

    def request(self, method: str, path: str, *, params: dict[str, Any] | None = None, json: Any = None) -> Any:
        """调用任意接口（路径相对 /api/v1）。返回解码后的 JSON（204 时为 None），非 2xx 抛出 APIError。"""
        response = self._http.request(method, path, params=params, json=json)
        _raise_for(response)
        return response.json() if response.content else None

    def paginate(self, fetch: Callable[[Any], Any]) -> Iterator[Any]:
        """逐项遍历游标分页的列表：``for i in client.paginate(lambda t: client.instances.list(page_token=t)): ...``。

        第一页传入 ``UNSET``，之后传入上一页的 ``next_page_token``。
        """
        token: str | None = None
        while True:
            page = fetch(token if token is not None else UNSET)
            yield from page.items
            token = _next_token(page)
            if token is None:
                return

    def wait_for_operation(self, operation_id: str, *, interval: float = 1.0, timeout: float = 600.0) -> Operation:
        """轮询异步操作直到完成：成功返回操作，失败抛出 OperationError，超时抛出 TimeoutError。"""
        deadline = time.monotonic() + timeout
        while True:
            done = _operation_result(self.instances.get_operation(operation_id), operation_id)
            if done is not None:
                return done
            if time.monotonic() + interval > deadline:
                raise TimeoutError(f"timed out waiting for operation {operation_id}")
            time.sleep(interval)

    def stream_events(
        self, *, scope: str = "mine", last_event_id: str | None = None, max_retry_delay: float = 30.0
    ) -> Generator[Event, None, None]:
        """订阅实例事件：断线后自动重连并用 Last-Event-ID 续传；收到 resync 时应重新拉取实例列表，
        如展示实例告警还应按游标分页重载事件历史（GET /instances/{instance}/events）直至恢复当前运行边界，
        遇 403/404 时清空已缓存告警。4xx（429 除外）抛出 APIError 并结束。
        提前退出请使用 contextlib.closing(...) 或显式调用 close() 立即释放底层连接。"""
        initial_delay = min(max_retry_delay, 0.5)
        last, delay = last_event_id, initial_delay
        while True:
            headers = {"Accept": "text/event-stream"}
            if last:
                headers["Last-Event-ID"] = last
            try:
                with self._http.stream(
                    "GET", "/events/stream", params={"scope": scope}, headers=headers, timeout=httpx.Timeout(None)
                ) as response:
                    if response.status_code != 200:
                        if 400 <= response.status_code < 500 and response.status_code != 429:
                            _raise_for(response)
                    elif _is_event_stream(response):
                        connected_at = time.monotonic()
                        received_event = False
                        parser = SSEParser()
                        try:
                            for line in response.iter_lines():
                                event = parser.feed(line)
                                if event is not None:
                                    received_event = True
                                    if event.id:
                                        last = event.id
                                    yield event
                        finally:
                            if received_event or time.monotonic() - connected_at >= initial_delay:
                                delay = initial_delay
            except httpx.TransportError:
                pass
            time.sleep(delay)
            delay = min(max_retry_delay, delay * 2)

    def close(self) -> None:
        self._http.close()

    def __enter__(self) -> Client:
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()


class AsyncClient(_AsyncResources):
    """异步客户端，参数与 ``Client`` 相同，方法为协程：``await client.instances.create(body=...)``。"""

    def __init__(
        self,
        base_url: str | None = None,
        *,
        api_key: str | None = None,
        access_token: str | None = None,
        refresh_token: str | None = None,
        tenant: str | None = None,
        timeout: float = 60.0,
        retry: Retry | None = None,
        auto_idempotency: bool = True,
        on_tokens: Callable[[Tokens], None] | None = None,
        transport: httpx.AsyncBaseTransport | None = None,
    ) -> None:
        base, self._state = _state(
            base_url, api_key, access_token, refresh_token, tenant, retry, auto_idempotency, on_tokens
        )
        self._http = httpx.AsyncClient(
            base_url=base + API_PREFIX,
            timeout=timeout,
            transport=AsyncTransport(self._state, transport or httpx.AsyncHTTPTransport()),
        )
        self._raw = _GenClient(base_url=base + API_PREFIX)
        self._raw.set_async_httpx_client(self._http)
        super().__init__()

    def _tenant_value(self) -> str:
        return self._state.tenant or ""

    @property
    def raw(self) -> _GenClient:
        return self._raw

    def set_tenant(self, tenant: str | None) -> None:
        self._state.tenant = tenant

    def set_tokens(self, tokens: Tokens) -> None:
        self._state.set_tokens(tokens)

    async def login(self, email: str, password: str) -> Tokens:
        res = await self.auth.login(body=_login_body(email, password))
        refresh = res.refresh_token if isinstance(res.refresh_token, str) else None
        tokens = Tokens(res.access_token, refresh)
        self.set_tokens(tokens)
        return tokens

    async def request(self, method: str, path: str, *, params: dict[str, Any] | None = None, json: Any = None) -> Any:
        response = await self._http.request(method, path, params=params, json=json)
        if not 200 <= response.status_code < 300:
            raise APIError.from_response(response.status_code, response.headers, response.content)
        return response.json() if response.content else None

    async def paginate(self, fetch: Callable[[Any], Awaitable[Any]]) -> AsyncIterator[Any]:
        token: str | None = None
        while True:
            page = await fetch(token if token is not None else UNSET)
            for item in page.items:
                yield item
            token = _next_token(page)
            if token is None:
                return

    async def wait_for_operation(
        self, operation_id: str, *, interval: float = 1.0, timeout: float = 600.0
    ) -> Operation:
        deadline = time.monotonic() + timeout
        while True:
            done = _operation_result(await self.instances.get_operation(operation_id), operation_id)
            if done is not None:
                return done
            if time.monotonic() + interval > deadline:
                raise TimeoutError(f"timed out waiting for operation {operation_id}")
            await asyncio.sleep(interval)

    async def stream_events(
        self, *, scope: str = "mine", last_event_id: str | None = None, max_retry_delay: float = 30.0
    ) -> AsyncGenerator[Event, None]:
        """订阅实例事件：断线后自动重连并用 Last-Event-ID 续传；收到 resync 时应重新拉取实例列表，
        如展示实例告警还应按游标分页重载事件历史（GET /instances/{instance}/events）直至恢复当前运行边界，
        遇 403/404 时清空已缓存告警。4xx（429 除外）抛出 APIError 并结束。
        提前退出请使用 contextlib.aclosing(...) 或显式调用 await aclose() 立即释放底层连接。"""
        initial_delay = min(max_retry_delay, 0.5)
        last, delay = last_event_id, initial_delay
        while True:
            headers = {"Accept": "text/event-stream"}
            if last:
                headers["Last-Event-ID"] = last
            try:
                async with self._http.stream(
                    "GET", "/events/stream", params={"scope": scope}, headers=headers, timeout=httpx.Timeout(None)
                ) as response:
                    if response.status_code != 200:
                        if 400 <= response.status_code < 500 and response.status_code != 429:
                            body = await response.aread()
                            raise APIError.from_response(response.status_code, response.headers, body)
                    elif _is_event_stream(response):
                        connected_at = time.monotonic()
                        received_event = False
                        parser = SSEParser()
                        try:
                            async for line in response.aiter_lines():
                                event = parser.feed(line)
                                if event is not None:
                                    received_event = True
                                    if event.id:
                                        last = event.id
                                    yield event
                        finally:
                            if received_event or time.monotonic() - connected_at >= initial_delay:
                                delay = initial_delay
            except httpx.TransportError:
                pass
            await asyncio.sleep(delay)
            delay = min(max_retry_delay, delay * 2)

    async def aclose(self) -> None:
        await self._http.aclose()

    async def __aenter__(self) -> AsyncClient:
        return self

    async def __aexit__(self, *exc: object) -> None:
        await self.aclose()
