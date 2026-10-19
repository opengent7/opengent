"""错误类型（AGENTS.md §7）。"""

from __future__ import annotations

import json
from collections.abc import Mapping
from typing import Any


class APIError(Exception):
    """平台 API 返回的错误。以 ``code`` 判断错误类型（``ErrorCodes``），不要解析 ``message``。"""

    def __init__(
        self,
        status: int,
        code: str,
        message: str,
        details: dict[str, Any] | None = None,
        request_id: str | None = None,
    ) -> None:
        super().__init__(f"{status} {code}: {message}" + (f" (request {request_id})" if request_id else ""))
        self.status = status
        self.code = code
        self.message = message
        self.details: dict[str, Any] = details or {}
        self.request_id = request_id

    @classmethod
    def from_response(cls, status: int, headers: Mapping[str, str], content: bytes) -> APIError:
        """从响应构造错误；响应体不是平台错误格式时使用通用错误码。"""
        request_id = headers.get("X-Request-Id") or None
        try:
            err = json.loads(content or b"null")
            err = err.get("error") if isinstance(err, dict) else None
        except ValueError:
            err = None
        if isinstance(err, dict) and isinstance(err.get("code"), str):
            details = err.get("details")
            return cls(
                status,
                err["code"],
                str(err.get("message") or err["code"]),
                details if isinstance(details, dict) else {},
                err.get("request_id") or request_id,
            )
        return cls(status, "INTERNAL" if status >= 500 else "UNKNOWN", "request failed", {}, request_id)


class OperationError(Exception):
    """等待的异步操作失败。"""

    def __init__(self, operation_id: str, code: str, message: str) -> None:
        super().__init__(f"operation {operation_id} failed: {code}: {message}")
        self.operation_id = operation_id
        self.code = code
        self.message = message


def _ok(response: Any) -> Any:
    """生成层响应：2xx 返回解析后的响应体，否则抛出 APIError。"""
    status = int(response.status_code)
    if 200 <= status < 300:
        return response.parsed if status != 204 else None
    raise APIError.from_response(status, response.headers, response.content)
