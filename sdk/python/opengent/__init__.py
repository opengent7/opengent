"""OpenGent 平台 API 的 Python 客户端。

提供同步 ``Client`` 与异步 ``AsyncClient``：认证与令牌刷新、租户头、重试与幂等、
错误类型、游标分页、等待操作完成与事件流重连。请求与响应模型在 ``opengent.models``。

    from opengent import Client
    from opengent.models import CreateInstanceRequest

    client = Client()  # 读取 OPENGENT_BASE_URL、OPENGENT_API_KEY、OPENGENT_TENANT
    out = client.instances.create(body=CreateInstanceRequest(name="dev", project_id="prj_…"))
    client.wait_for_operation(out.operation.id)
"""

from ._client import AsyncClient, Client, environment_id_applied
from ._errorcodes import ErrorCodes
from ._errors import APIError, OperationError
from ._sse import Event
from ._transport import Retry, Tokens
from ._version import __version__

__all__ = [
    "APIError",
    "AsyncClient",
    "Client",
    "ErrorCodes",
    "Event",
    "OperationError",
    "Retry",
    "Tokens",
    "__version__",
    "environment_id_applied",
]
