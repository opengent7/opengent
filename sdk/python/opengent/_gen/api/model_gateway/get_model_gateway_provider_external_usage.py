import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_external_usage import ModelGatewayExternalUsage
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    request_id: Union[Unset, str] = UNSET,
    token_name: Union[Unset, str] = UNSET,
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

    params["request_id"] = request_id

    params["token_name"] = token_name


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/providers/{provider}/external-usage".format(provider=provider,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayExternalUsage]]:
    if response.status_code == 200:
        response_200 = ModelGatewayExternalUsage.from_dict(response.json())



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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayExternalUsage]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    request_id: Union[Unset, str] = UNSET,
    token_name: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayExternalUsage]]:
    """ 读取后端上报的用量

     租户管理员。经 Gateway 实时读取外部后端上报的用量（能力 `usage.read`）：Sub2API 推理 Key 的今天与全部合计、每日用量（UTC 日期）与按模型统计
    （按后端时区划分日期），费用按口径分列（`standard` 标准费用、`actual` 倍率后实际扣除，美元，不混加）。New API 需要 `self` 管理级别（普通用户的
    PAT）：范围合计、每日与按模型的聚合（`GET /api/data/self`，额度点数，只有 Token 总数，`total_tokens_only: true`），以及范围内最近的
    100 条消费日志（能力 `usage.reconcile`，`GET /api/log/self`，`requests`，更多时 `requests_truncated`）——只有请求 ID（与
    OpenGent
    尝试记录的 `backend_trace_id` 相同）、时间、模型、分组、令牌 ID、输入 / 输出 Token、扣除额度、耗时与是否流式；日志正文、IP、用户名等不返回。
    `request_id` / `token_name` 筛选请求明细。连接具备 `dedicated` 级别时：New API 改读全部用户的聚合与日志（`GET /api/data/`、
    `GET /api/log/`，管理员 PAT 的 `log:read`）；Sub2API 另用 Admin API Key 读连接分组最近 100 条管理员用量作为请求明细（请求 ID 去掉
    `client:` 前缀后与 `backend_trace_id` 相同，`total_cost` / `actual_cost` 分列为 `costs`，失败时
    `requests_error_class`，不影响用量）；
    CLIProxyAPI（只有 dedicated）只有按凭据的成功 / 失败请求数（`unit: requests`、`period: since_restart`）。日期范围 `from` /
    `to`（UTC，含两端）默认截至今天的近 30 天，最多回溯 90 天。其余规则同
    `external-quota`：后端上报、不进入账本、只有白名单字段、读取失败也是 `200`。写审计 `getModelGatewayProviderExternalUsage`（参数只有能力、
    结果分类、天数、模型数、请求数与是否筛选）。错误码：`INVALID_ARGUMENT`（日期范围或筛选）、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        request_id (Union[Unset, str]):
        token_name (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalUsage]]
     """


    kwargs = _get_kwargs(
        provider=provider,
from_=from_,
to=to,
request_id=request_id,
token_name=token_name,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    request_id: Union[Unset, str] = UNSET,
    token_name: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayExternalUsage]]:
    """ 读取后端上报的用量

     租户管理员。经 Gateway 实时读取外部后端上报的用量（能力 `usage.read`）：Sub2API 推理 Key 的今天与全部合计、每日用量（UTC 日期）与按模型统计
    （按后端时区划分日期），费用按口径分列（`standard` 标准费用、`actual` 倍率后实际扣除，美元，不混加）。New API 需要 `self` 管理级别（普通用户的
    PAT）：范围合计、每日与按模型的聚合（`GET /api/data/self`，额度点数，只有 Token 总数，`total_tokens_only: true`），以及范围内最近的
    100 条消费日志（能力 `usage.reconcile`，`GET /api/log/self`，`requests`，更多时 `requests_truncated`）——只有请求 ID（与
    OpenGent
    尝试记录的 `backend_trace_id` 相同）、时间、模型、分组、令牌 ID、输入 / 输出 Token、扣除额度、耗时与是否流式；日志正文、IP、用户名等不返回。
    `request_id` / `token_name` 筛选请求明细。连接具备 `dedicated` 级别时：New API 改读全部用户的聚合与日志（`GET /api/data/`、
    `GET /api/log/`，管理员 PAT 的 `log:read`）；Sub2API 另用 Admin API Key 读连接分组最近 100 条管理员用量作为请求明细（请求 ID 去掉
    `client:` 前缀后与 `backend_trace_id` 相同，`total_cost` / `actual_cost` 分列为 `costs`，失败时
    `requests_error_class`，不影响用量）；
    CLIProxyAPI（只有 dedicated）只有按凭据的成功 / 失败请求数（`unit: requests`、`period: since_restart`）。日期范围 `from` /
    `to`（UTC，含两端）默认截至今天的近 30 天，最多回溯 90 天。其余规则同
    `external-quota`：后端上报、不进入账本、只有白名单字段、读取失败也是 `200`。写审计 `getModelGatewayProviderExternalUsage`（参数只有能力、
    结果分类、天数、模型数、请求数与是否筛选）。错误码：`INVALID_ARGUMENT`（日期范围或筛选）、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        request_id (Union[Unset, str]):
        token_name (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalUsage]
     """


    return sync_detailed(
        provider=provider,
client=client,
from_=from_,
to=to,
request_id=request_id,
token_name=token_name,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    request_id: Union[Unset, str] = UNSET,
    token_name: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayExternalUsage]]:
    """ 读取后端上报的用量

     租户管理员。经 Gateway 实时读取外部后端上报的用量（能力 `usage.read`）：Sub2API 推理 Key 的今天与全部合计、每日用量（UTC 日期）与按模型统计
    （按后端时区划分日期），费用按口径分列（`standard` 标准费用、`actual` 倍率后实际扣除，美元，不混加）。New API 需要 `self` 管理级别（普通用户的
    PAT）：范围合计、每日与按模型的聚合（`GET /api/data/self`，额度点数，只有 Token 总数，`total_tokens_only: true`），以及范围内最近的
    100 条消费日志（能力 `usage.reconcile`，`GET /api/log/self`，`requests`，更多时 `requests_truncated`）——只有请求 ID（与
    OpenGent
    尝试记录的 `backend_trace_id` 相同）、时间、模型、分组、令牌 ID、输入 / 输出 Token、扣除额度、耗时与是否流式；日志正文、IP、用户名等不返回。
    `request_id` / `token_name` 筛选请求明细。连接具备 `dedicated` 级别时：New API 改读全部用户的聚合与日志（`GET /api/data/`、
    `GET /api/log/`，管理员 PAT 的 `log:read`）；Sub2API 另用 Admin API Key 读连接分组最近 100 条管理员用量作为请求明细（请求 ID 去掉
    `client:` 前缀后与 `backend_trace_id` 相同，`total_cost` / `actual_cost` 分列为 `costs`，失败时
    `requests_error_class`，不影响用量）；
    CLIProxyAPI（只有 dedicated）只有按凭据的成功 / 失败请求数（`unit: requests`、`period: since_restart`）。日期范围 `from` /
    `to`（UTC，含两端）默认截至今天的近 30 天，最多回溯 90 天。其余规则同
    `external-quota`：后端上报、不进入账本、只有白名单字段、读取失败也是 `200`。写审计 `getModelGatewayProviderExternalUsage`（参数只有能力、
    结果分类、天数、模型数、请求数与是否筛选）。错误码：`INVALID_ARGUMENT`（日期范围或筛选）、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        request_id (Union[Unset, str]):
        token_name (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalUsage]]
     """


    kwargs = _get_kwargs(
        provider=provider,
from_=from_,
to=to,
request_id=request_id,
token_name=token_name,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    request_id: Union[Unset, str] = UNSET,
    token_name: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayExternalUsage]]:
    """ 读取后端上报的用量

     租户管理员。经 Gateway 实时读取外部后端上报的用量（能力 `usage.read`）：Sub2API 推理 Key 的今天与全部合计、每日用量（UTC 日期）与按模型统计
    （按后端时区划分日期），费用按口径分列（`standard` 标准费用、`actual` 倍率后实际扣除，美元，不混加）。New API 需要 `self` 管理级别（普通用户的
    PAT）：范围合计、每日与按模型的聚合（`GET /api/data/self`，额度点数，只有 Token 总数，`total_tokens_only: true`），以及范围内最近的
    100 条消费日志（能力 `usage.reconcile`，`GET /api/log/self`，`requests`，更多时 `requests_truncated`）——只有请求 ID（与
    OpenGent
    尝试记录的 `backend_trace_id` 相同）、时间、模型、分组、令牌 ID、输入 / 输出 Token、扣除额度、耗时与是否流式；日志正文、IP、用户名等不返回。
    `request_id` / `token_name` 筛选请求明细。连接具备 `dedicated` 级别时：New API 改读全部用户的聚合与日志（`GET /api/data/`、
    `GET /api/log/`，管理员 PAT 的 `log:read`）；Sub2API 另用 Admin API Key 读连接分组最近 100 条管理员用量作为请求明细（请求 ID 去掉
    `client:` 前缀后与 `backend_trace_id` 相同，`total_cost` / `actual_cost` 分列为 `costs`，失败时
    `requests_error_class`，不影响用量）；
    CLIProxyAPI（只有 dedicated）只有按凭据的成功 / 失败请求数（`unit: requests`、`period: since_restart`）。日期范围 `from` /
    `to`（UTC，含两端）默认截至今天的近 30 天，最多回溯 90 天。其余规则同
    `external-quota`：后端上报、不进入账本、只有白名单字段、读取失败也是 `200`。写审计 `getModelGatewayProviderExternalUsage`（参数只有能力、
    结果分类、天数、模型数、请求数与是否筛选）。错误码：`INVALID_ARGUMENT`（日期范围或筛选）、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        request_id (Union[Unset, str]):
        token_name (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalUsage]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
from_=from_,
to=to,
request_id=request_id,
token_name=token_name,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
