"""httpx 传输层：认证、租户头、客户端标识、自动 Idempotency-Key、重试与令牌刷新。"""

from __future__ import annotations

import asyncio
import random
import re
import threading
import time
import uuid
from collections.abc import Callable
from dataclasses import dataclass, field

import httpx

from ._idempotency import IDEMPOTENT_WRITES
from ._version import __version__

USER_AGENT = f"opengent-sdk-python/{__version__}"
TENANT_HEADER = "X-OpenGent-Tenant"
RETRY_STATUS = {429, 502, 503, 504}
API_PREFIX = "/api/v1"
_IDEMPOTENT_WRITES = [
    (method, re.compile("^" + "[^/]+".join(re.escape(part) for part in re.split(r"\{[^}]+\}", path)) + "$"))
    for method, path in IDEMPOTENT_WRITES
]


def supports_idempotency(request: httpx.Request) -> bool:
    """契约是否为该写请求声明了 Idempotency-Key（与 Go、TypeScript SDK 同一规则）；未知路径按不支持处理。"""
    path = request.url.path
    i = path.find(API_PREFIX + "/")
    if i < 0:
        return False
    path = path[i + len(API_PREFIX) :]
    return any(m == request.method and p.match(path) for m, p in _IDEMPOTENT_WRITES)


@dataclass
class Retry:
    """重试网络错误与 429 / 502 / 503 / 504，只对 GET / HEAD，或契约声明了 Idempotency-Key 且带着它的写请求。"""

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

    def decorate(self, request: httpx.Request, supported: bool) -> tuple[str | None, bool]:
        """补充请求头；返回使用的令牌与是否由调用方显式设置了 Authorization。"""
        access = self.access_token
        explicit = "Authorization" in request.headers
        if not explicit and access:
            request.headers["Authorization"] = f"Bearer {access}"
        if self.tenant and not request.headers.get(TENANT_HEADER):
            request.headers[TENANT_HEADER] = self.tenant
        request.headers["User-Agent"] = USER_AGENT
        # 只为契约声明了幂等键的已认证写请求自动添加：公开接口与返回一次性凭据的接口
        # （API Token、服务账号 Key、注册令牌、Gateway 票据、实例配对、创建租户等）服务端不重放，
        # 不添加，也就不会自动重试。
        if self.auto_idempotency and "Idempotency-Key" not in request.headers and (access or explicit) and supported:
            request.headers["Idempotency-Key"] = uuid.uuid4().hex
        return access, explicit

    def retryable(self, request: httpx.Request, supported: bool) -> bool:
        if request.method in ("GET", "HEAD"):
            return True
        return "Idempotency-Key" in request.headers and supported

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
            if response.status_code in (401, 403):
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

    def _send(self, request: httpx.Request, retryable: bool) -> httpx.Response:
        attempts = self._s.retry.attempts if retryable else 1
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
        supported = supports_idempotency(request)
        used, explicit = self._s.decorate(request, supported)
        retryable = self._s.retryable(request, supported)
        can_refresh = self._s.can_refresh(request, explicit)
        if retryable or can_refresh:
            request.read()
        response = self._send(request, retryable)
        if response.status_code != 401 or not can_refresh:
            return response
        try:
            with self._refresh_lock:
                ok = self._s.access_token not in (None, used)
                if not ok:
                    r = self._inner.handle_request(self._s.refresh_request())
                    try:
                        r.read()
                        ok = self._s.refreshed(r)
                    finally:
                        r.close()
        except Exception:
            response.close()
            raise
        if not ok:
            return response
        response.close()
        request.headers["Authorization"] = f"Bearer {self._s.access_token}"
        return self._send(request, retryable)

    def close(self) -> None:
        self._inner.close()


class AsyncTransport(httpx.AsyncBaseTransport):
    def __init__(self, state: _State, inner: httpx.AsyncBaseTransport) -> None:
        self._s = state
        self._inner = inner
        self._refresh_lock = asyncio.Lock()

    async def _send(self, request: httpx.Request, retryable: bool) -> httpx.Response:
        attempts = self._s.retry.attempts if retryable else 1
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
        supported = supports_idempotency(request)
        used, explicit = self._s.decorate(request, supported)
        retryable = self._s.retryable(request, supported)
        can_refresh = self._s.can_refresh(request, explicit)
        if retryable or can_refresh:
            await request.aread()
        response = await self._send(request, retryable)
        if response.status_code != 401 or not can_refresh:
            return response
        try:
            async with self._refresh_lock:
                ok = self._s.access_token not in (None, used)
                if not ok:
                    r = await self._inner.handle_async_request(self._s.refresh_request())
                    try:
                        await r.aread()
                        ok = self._s.refreshed(r)
                    finally:
                        await r.aclose()
        except Exception:
            await response.aclose()
            raise
        if not ok:
            return response
        await response.aclose()
        request.headers["Authorization"] = f"Bearer {self._s.access_token}"
        return await self._send(request, retryable)

    async def aclose(self) -> None:
        await self._inner.aclose()
