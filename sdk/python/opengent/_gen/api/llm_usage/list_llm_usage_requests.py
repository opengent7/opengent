import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_llm_usage_requests_status import ListLlmUsageRequestsStatus
from ...models.llm_usage_request_list import LlmUsageRequestList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    model: Union[Unset, str] = UNSET,
    status: Union[Unset, ListLlmUsageRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    json_from_: Union[Unset, str] = UNSET
    if not isinstance(from_, Unset):
        json_from_ = from_.isoformat()
    params["from"] = json_from_

    json_to: Union[Unset, str] = UNSET
    if not isinstance(to, Unset):
        json_to = to.isoformat()
    params["to"] = json_to

    params["tz"] = tz

    params["project_id"] = project_id

    params["user_id"] = user_id

    params["model"] = model

    json_status: Union[Unset, str] = UNSET
    if not isinstance(status, Unset):
        json_status = status.value

    params["status"] = json_status

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/usage/llm/requests",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, LlmUsageRequestList]]:
    if response.status_code == 200:
        response_200 = LlmUsageRequestList.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, LlmUsageRequestList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    model: Union[Unset, str] = UNSET,
    status: Union[Unset, ListLlmUsageRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LlmUsageRequestList]]:
    """ LLM 请求明细

     当前租户一段日期内（按 `tz` 划分）的 LLM 请求明细，每个终态请求一行，按时间倒序游标分页。数据来自原始请求事件，
    **原始事件保留 30 天**，更早的日期没有明细（按天与分组的汇总见 `getLlmUsageOverview` / `getLlmUsageReport`）。
    字段：时间、项目、成员、应用（调用方 Agent，由客户端协议推断：Anthropic Messages → Claude Code，OpenAI Responses →
    Codex，OpenAI Chat → Qwen Code 等；无法判断时为空，见 `protocol_path`）、请求与服务模型、新增输入（不含缓存）/ 输出 /
    缓存命中 Token（没有报告用量时省略）、内部估算费用（USD，未计价时省略）、速度（输出 Token ÷ 首字节之后的耗时）、
    首字节耗时、总耗时与状态（含错误类别）。只有元数据：不返回请求或响应正文、密钥、连接账户与上游响应 ID。
    范围同 `getLlmUsageOverview`：租户管理员与审计员看全租户，项目管理员只看所管理的项目，其他成员 403（用
    `listMyLlmUsageRequests` 看自己的请求）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        user_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        model (Union[Unset, str]):  Example: claude-sonnet-4-5.
        status (Union[Unset, ListLlmUsageRequestsStatus]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LlmUsageRequestList]]
     """


    kwargs = _get_kwargs(
        from_=from_,
to=to,
tz=tz,
project_id=project_id,
user_id=user_id,
model=model,
status=status,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    model: Union[Unset, str] = UNSET,
    status: Union[Unset, ListLlmUsageRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LlmUsageRequestList]]:
    """ LLM 请求明细

     当前租户一段日期内（按 `tz` 划分）的 LLM 请求明细，每个终态请求一行，按时间倒序游标分页。数据来自原始请求事件，
    **原始事件保留 30 天**，更早的日期没有明细（按天与分组的汇总见 `getLlmUsageOverview` / `getLlmUsageReport`）。
    字段：时间、项目、成员、应用（调用方 Agent，由客户端协议推断：Anthropic Messages → Claude Code，OpenAI Responses →
    Codex，OpenAI Chat → Qwen Code 等；无法判断时为空，见 `protocol_path`）、请求与服务模型、新增输入（不含缓存）/ 输出 /
    缓存命中 Token（没有报告用量时省略）、内部估算费用（USD，未计价时省略）、速度（输出 Token ÷ 首字节之后的耗时）、
    首字节耗时、总耗时与状态（含错误类别）。只有元数据：不返回请求或响应正文、密钥、连接账户与上游响应 ID。
    范围同 `getLlmUsageOverview`：租户管理员与审计员看全租户，项目管理员只看所管理的项目，其他成员 403（用
    `listMyLlmUsageRequests` 看自己的请求）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        user_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        model (Union[Unset, str]):  Example: claude-sonnet-4-5.
        status (Union[Unset, ListLlmUsageRequestsStatus]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LlmUsageRequestList]
     """


    return sync_detailed(
        client=client,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
user_id=user_id,
model=model,
status=status,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    model: Union[Unset, str] = UNSET,
    status: Union[Unset, ListLlmUsageRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LlmUsageRequestList]]:
    """ LLM 请求明细

     当前租户一段日期内（按 `tz` 划分）的 LLM 请求明细，每个终态请求一行，按时间倒序游标分页。数据来自原始请求事件，
    **原始事件保留 30 天**，更早的日期没有明细（按天与分组的汇总见 `getLlmUsageOverview` / `getLlmUsageReport`）。
    字段：时间、项目、成员、应用（调用方 Agent，由客户端协议推断：Anthropic Messages → Claude Code，OpenAI Responses →
    Codex，OpenAI Chat → Qwen Code 等；无法判断时为空，见 `protocol_path`）、请求与服务模型、新增输入（不含缓存）/ 输出 /
    缓存命中 Token（没有报告用量时省略）、内部估算费用（USD，未计价时省略）、速度（输出 Token ÷ 首字节之后的耗时）、
    首字节耗时、总耗时与状态（含错误类别）。只有元数据：不返回请求或响应正文、密钥、连接账户与上游响应 ID。
    范围同 `getLlmUsageOverview`：租户管理员与审计员看全租户，项目管理员只看所管理的项目，其他成员 403（用
    `listMyLlmUsageRequests` 看自己的请求）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        user_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        model (Union[Unset, str]):  Example: claude-sonnet-4-5.
        status (Union[Unset, ListLlmUsageRequestsStatus]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LlmUsageRequestList]]
     """


    kwargs = _get_kwargs(
        from_=from_,
to=to,
tz=tz,
project_id=project_id,
user_id=user_id,
model=model,
status=status,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    user_id: Union[Unset, str] = UNSET,
    model: Union[Unset, str] = UNSET,
    status: Union[Unset, ListLlmUsageRequestsStatus] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LlmUsageRequestList]]:
    """ LLM 请求明细

     当前租户一段日期内（按 `tz` 划分）的 LLM 请求明细，每个终态请求一行，按时间倒序游标分页。数据来自原始请求事件，
    **原始事件保留 30 天**，更早的日期没有明细（按天与分组的汇总见 `getLlmUsageOverview` / `getLlmUsageReport`）。
    字段：时间、项目、成员、应用（调用方 Agent，由客户端协议推断：Anthropic Messages → Claude Code，OpenAI Responses →
    Codex，OpenAI Chat → Qwen Code 等；无法判断时为空，见 `protocol_path`）、请求与服务模型、新增输入（不含缓存）/ 输出 /
    缓存命中 Token（没有报告用量时省略）、内部估算费用（USD，未计价时省略）、速度（输出 Token ÷ 首字节之后的耗时）、
    首字节耗时、总耗时与状态（含错误类别）。只有元数据：不返回请求或响应正文、密钥、连接账户与上游响应 ID。
    范围同 `getLlmUsageOverview`：租户管理员与审计员看全租户，项目管理员只看所管理的项目，其他成员 403（用
    `listMyLlmUsageRequests` 看自己的请求）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        user_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        model (Union[Unset, str]):  Example: claude-sonnet-4-5.
        status (Union[Unset, ListLlmUsageRequestsStatus]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LlmUsageRequestList]
     """


    return (await asyncio_detailed(
        client=client,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
user_id=user_id,
model=model,
status=status,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
