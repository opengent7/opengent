"""OpenGent 平台 API 的 Python 客户端（AGENTS.md §7）。

生成层在 ``opengent._gen``（openapi-python-client，来自 server/api/openapi.yaml，不要手改）；本包是封装层：认证与令牌
刷新、租户头、重试与幂等、错误类型、分页、等待操作完成与事件流重连。模型类型在 ``opengent.models``。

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
