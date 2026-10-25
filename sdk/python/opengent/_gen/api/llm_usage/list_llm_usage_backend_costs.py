import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.llm_backend_cost_list import LlmBackendCostList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    provider_id: Union[Unset, str] = UNSET,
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

    params["provider_id"] = provider_id

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/usage/llm/backend-costs",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, LlmBackendCostList]]:
    if response.status_code == 200:
        response_200 = LlmBackendCostList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, LlmBackendCostList]]:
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
    provider_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LlmBackendCostList]]:
    """ 外部后端上报的实际费用

     只有租户管理员（以及租户视图中的超级管理员）：项目管理员、审计员与成员 `PERMISSION_DENIED`（第 202 项）。列出
    `syncModelGatewayProviderBackendCosts`
    记录的后端费用（`cost_source = backend`），按尝试开始时间倒序游标分页；`totals` 按连接与原始单位合计（不同单位不相加）。每行带对应尝试的目录估算
    （`reversed_estimate_usd`，`estimate_reversed: true`）：在这份报表中它被后端费用替代，账本中的估算不删除。只有请求 / 尝试 ID、后端请求 ID、
    连接与金额，没有成员、项目、实例与正文，也不分摊到成员。日期为 UTC（含两端），默认最近 7 天、最长 30 天、最早为今天之前 29 天（原始记录
    保留 30 天）。租户安全策略 `record_backend_cost` 关闭时仍可读取已记录的条目。错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        provider_id (Union[Unset, str]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LlmBackendCostList]]
     """


    kwargs = _get_kwargs(
        from_=from_,
to=to,
provider_id=provider_id,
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
    provider_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LlmBackendCostList]]:
    """ 外部后端上报的实际费用

     只有租户管理员（以及租户视图中的超级管理员）：项目管理员、审计员与成员 `PERMISSION_DENIED`（第 202 项）。列出
    `syncModelGatewayProviderBackendCosts`
    记录的后端费用（`cost_source = backend`），按尝试开始时间倒序游标分页；`totals` 按连接与原始单位合计（不同单位不相加）。每行带对应尝试的目录估算
    （`reversed_estimate_usd`，`estimate_reversed: true`）：在这份报表中它被后端费用替代，账本中的估算不删除。只有请求 / 尝试 ID、后端请求 ID、
    连接与金额，没有成员、项目、实例与正文，也不分摊到成员。日期为 UTC（含两端），默认最近 7 天、最长 30 天、最早为今天之前 29 天（原始记录
    保留 30 天）。租户安全策略 `record_backend_cost` 关闭时仍可读取已记录的条目。错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        provider_id (Union[Unset, str]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LlmBackendCostList]
     """


    return sync_detailed(
        client=client,
from_=from_,
to=to,
provider_id=provider_id,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    provider_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LlmBackendCostList]]:
    """ 外部后端上报的实际费用

     只有租户管理员（以及租户视图中的超级管理员）：项目管理员、审计员与成员 `PERMISSION_DENIED`（第 202 项）。列出
    `syncModelGatewayProviderBackendCosts`
    记录的后端费用（`cost_source = backend`），按尝试开始时间倒序游标分页；`totals` 按连接与原始单位合计（不同单位不相加）。每行带对应尝试的目录估算
    （`reversed_estimate_usd`，`estimate_reversed: true`）：在这份报表中它被后端费用替代，账本中的估算不删除。只有请求 / 尝试 ID、后端请求 ID、
    连接与金额，没有成员、项目、实例与正文，也不分摊到成员。日期为 UTC（含两端），默认最近 7 天、最长 30 天、最早为今天之前 29 天（原始记录
    保留 30 天）。租户安全策略 `record_backend_cost` 关闭时仍可读取已记录的条目。错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        provider_id (Union[Unset, str]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LlmBackendCostList]]
     """


    kwargs = _get_kwargs(
        from_=from_,
to=to,
provider_id=provider_id,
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
    provider_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LlmBackendCostList]]:
    """ 外部后端上报的实际费用

     只有租户管理员（以及租户视图中的超级管理员）：项目管理员、审计员与成员 `PERMISSION_DENIED`（第 202 项）。列出
    `syncModelGatewayProviderBackendCosts`
    记录的后端费用（`cost_source = backend`），按尝试开始时间倒序游标分页；`totals` 按连接与原始单位合计（不同单位不相加）。每行带对应尝试的目录估算
    （`reversed_estimate_usd`，`estimate_reversed: true`）：在这份报表中它被后端费用替代，账本中的估算不删除。只有请求 / 尝试 ID、后端请求 ID、
    连接与金额，没有成员、项目、实例与正文，也不分摊到成员。日期为 UTC（含两端），默认最近 7 天、最长 30 天、最早为今天之前 29 天（原始记录
    保留 30 天）。租户安全策略 `record_backend_cost` 关闭时仍可读取已记录的条目。错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        provider_id (Union[Unset, str]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LlmBackendCostList]
     """


    return (await asyncio_detailed(
        client=client,
from_=from_,
to=to,
provider_id=provider_id,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
