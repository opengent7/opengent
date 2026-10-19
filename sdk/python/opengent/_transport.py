"""httpx 传输层：认证、租户头、客户端标识、自动 Idempotency-Key、重试与令牌刷新。"""

from __future__ import annotations

import asyncio
import random
import threading
import time
import uuid
from collections.abc import Callable
from dataclasses import dataclass, field

import httpx

from ._version import __version__

USER_AGENT = f"opengent-sdk-python/{__version__}"
TENANT_HEADER = "X-OpenGent-Tenant"
RETRY_STATUS = {429, 502, 503, 504}
IDEMPOTENT_METHODS = {"GET", "HEAD", "PUT", "DELETE"}


@dataclass
class Retry:
    """重试网络错误与 429 / 502 / 503 / 504，只对幂等请求（GET / HEAD / PUT / DELETE 或带 Idempotency-Key）。"""

    attempts: int = 3
    base_delay: float = 0.2
    max_delay: float = 5.0


@dataclass
class Tokens:
    """登录或刷新得到的令牌。"""

    access_token: str
    refresh_token: str | None = None


@dataclass
class _State:
    access_token: str | None
    refresh_token: str | None
    tenant: str | None
    api_key: bool
    refresh_url: str
    auto_idempotency: bool
    retry: Retry
    on_tokens: Callable[[Tokens], None] | None
    lock: threading.Lock = field(default_factory=threading.Lock)

    def set_tokens(self, t: Tokens) -> None:
        with self.lock:
            self.access_token = t.access_token
            if t.refresh_token:
                self.refresh_token = t.refresh_token
        if self.on_tokens:
            self.on_tokens(Tokens(t.access_token, self.refresh_token))

    def decorate(self, request: httpx.Request) -> tuple[str | None, bool]:
        """补充请求头；返回使用的令牌与是否由调用方显式设置了 Authorization。"""
        access = self.access_token
        explicit = "Authorization" in request.headers
        if not explicit and access:
            request.headers["Authorization"] = f"Bearer {access}"
        if self.tenant and not request.headers.get(TENANT_HEADER):
            request.headers[TENANT_HEADER] = self.tenant
        request.headers["User-Agent"] = USER_AGENT
        # 服务端只对已认证的写请求保存幂等记录：公开接口（登录、SSO 验证）不自动添加，也就不会自动重试。
        if (
            self.auto_idempotency
            and request.method in ("POST", "PATCH")
            and "Idempotency-Key" not in request.headers
            and (access or explicit)
        ):
            request.headers["Idempotency-Key"] = uuid.uuid4().hex
        return access, explicit

    def retryable(self, request: httpx.Request) -> bool:
        return request.method in IDEMPOTENT_METHODS or "Idempotency-Key" in request.headers

    def delay(self, attempt: int, response: httpx.Response | None) -> float:
        if response is not None:
            after = response.headers.get("Retry-After", "")
            if after.isdigit() and int(after) > 0:
                return min(float(after), 60.0)
        d = min(self.retry.max_delay, self.retry.base_delay * 2 ** (attempt - 1))
        return d * (0.5 + random.random() / 2)

    def can_refresh(self, request: httpx.Request, explicit: bool) -> bool:
        return not explicit and not self.api_key and bool(self.refresh_token) and str(request.url) != self.refresh_url

    def refresh_request(self) -> httpx.Request:
        return httpx.Request(
            "POST",
            self.refresh_url,
            json={"refresh_token": self.refresh_token},
            headers={"User-Agent": USER_AGENT},
        )

    def refreshed(self, response: httpx.Response) -> bool:
        if response.status_code != 200:
            with self.lock:
                self.access_token = None
            return False
        body = response.json()
        self.set_tokens(Tokens(body["access_token"], body.get("refresh_token")))
        return True


class SyncTransport(httpx.BaseTransport):
    def __init__(self, state: _State, inner: httpx.BaseTransport) -> None:
        self._s = state
        self._inner = inner
        self._refresh_lock = threading.Lock()

    def _send(self, request: httpx.Request) -> httpx.Response:
        attempts = self._s.retry.attempts if self._s.retryable(request) else 1
        for attempt in range(1, max(1, attempts) + 1):
            last = attempt >= attempts
            try:
                response = self._inner.handle_request(request)
            except httpx.TransportError:
                if last:
                    raise
                time.sleep(self._s.delay(attempt, None))
                continue
            if last or response.status_code not in RETRY_STATUS:
                return response
            response.read()
            response.close()
            time.sleep(self._s.delay(attempt, response))
        raise AssertionError("unreachable")

    def handle_request(self, request: httpx.Request) -> httpx.Response:
        request.read()
        used, explicit = self._s.decorate(request)
        response = self._send(request)
        if response.status_code != 401 or not self._s.can_refresh(request, explicit):
            return response
        with self._refresh_lock:
            ok = self._s.access_token not in (None, used)
            if not ok:
                r = self._inner.handle_request(self._s.refresh_request())
                r.read()
                ok = self._s.refreshed(r)
        if not ok:
            return response
        response.close()
        request.headers["Authorization"] = f"Bearer {self._s.access_token}"
        return self._send(request)

    def close(self) -> None:
        self._inner.close()


class AsyncTransport(httpx.AsyncBaseTransport):
    def __init__(self, state: _State, inner: httpx.AsyncBaseTransport) -> None:
        self._s = state
        self._inner = inner
        self._refresh_lock = asyncio.Lock()

    async def _send(self, request: httpx.Request) -> httpx.Response:
        attempts = self._s.retry.attempts if self._s.retryable(request) else 1
        for attempt in range(1, max(1, attempts) + 1):
            last = attempt >= attempts
            try:
                response = await self._inner.handle_async_request(request)
            except httpx.TransportError:
                if last:
                    raise
                await asyncio.sleep(self._s.delay(attempt, None))
                continue
            if last or response.status_code not in RETRY_STATUS:
                return response
            await response.aread()
            await response.aclose()
            await asyncio.sleep(self._s.delay(attempt, response))
        raise AssertionError("unreachable")

    async def handle_async_request(self, request: httpx.Request) -> httpx.Response:
        await request.aread()
        used, explicit = self._s.decorate(request)
        response = await self._send(request)
        if response.status_code != 401 or not self._s.can_refresh(request, explicit):
            return response
        async with self._refresh_lock:
            ok = self._s.access_token not in (None, used)
            if not ok:
                r = await self._inner.handle_async_request(self._s.refresh_request())
                await r.aread()
                ok = self._s.refreshed(r)
        if not ok:
            return response
        await response.aclose()
        request.headers["Authorization"] = f"Bearer {self._s.access_token}"
        return await self._send(request)

    async def aclose(self) -> None:
        await self._inner.aclose()
