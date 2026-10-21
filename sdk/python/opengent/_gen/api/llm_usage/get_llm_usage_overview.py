import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.llm_usage_overview import LlmUsageOverview
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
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


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/usage/llm",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, LlmUsageOverview]]:
    if response.status_code == 200:
        response_200 = LlmUsageOverview.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, LlmUsageOverview]]:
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
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LlmUsageOverview]]:
    """ LLM 用量总览

     当前租户一段日期内的 LLM 请求总览：合计与按天（按 `tz` 划分，没有请求的日期为 0）的请求数、失败 / 拒绝 / 中止数、
    Token 与平均耗时（M6 L 阶段 3，plan-model-gateway-plugins.md §5.4、§11 第 5、7 项）。数据来自按小时汇总的账本，
    最近一小时可能尚未汇总。范围：租户管理员与审计员（只读）看全租户；项目管理员只看所管理的项目；其他成员 403（用
    `getMyLlmUsage` 看自己的用量）。估算费用（`cost`、`total_cost`）只返回给租户管理员与超级管理员，是按模型目录价格的
    内部估算，不是供应商账单、不能用于结算；不同币种分列不相加；没有估算费用的请求计入 `unpriced_request_count`（不是 0）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LlmUsageOverview]]
     """


    kwargs = _get_kwargs(
        from_=from_,
to=to,
tz=tz,
project_id=project_id,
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
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LlmUsageOverview]]:
    """ LLM 用量总览

     当前租户一段日期内的 LLM 请求总览：合计与按天（按 `tz` 划分，没有请求的日期为 0）的请求数、失败 / 拒绝 / 中止数、
    Token 与平均耗时（M6 L 阶段 3，plan-model-gateway-plugins.md §5.4、§11 第 5、7 项）。数据来自按小时汇总的账本，
    最近一小时可能尚未汇总。范围：租户管理员与审计员（只读）看全租户；项目管理员只看所管理的项目；其他成员 403（用
    `getMyLlmUsage` 看自己的用量）。估算费用（`cost`、`total_cost`）只返回给租户管理员与超级管理员，是按模型目录价格的
    内部估算，不是供应商账单、不能用于结算；不同币种分列不相加；没有估算费用的请求计入 `unpriced_request_count`（不是 0）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LlmUsageOverview]
     """


    return sync_detailed(
        client=client,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LlmUsageOverview]]:
    """ LLM 用量总览

     当前租户一段日期内的 LLM 请求总览：合计与按天（按 `tz` 划分，没有请求的日期为 0）的请求数、失败 / 拒绝 / 中止数、
    Token 与平均耗时（M6 L 阶段 3，plan-model-gateway-plugins.md §5.4、§11 第 5、7 项）。数据来自按小时汇总的账本，
    最近一小时可能尚未汇总。范围：租户管理员与审计员（只读）看全租户；项目管理员只看所管理的项目；其他成员 403（用
    `getMyLlmUsage` 看自己的用量）。估算费用（`cost`、`total_cost`）只返回给租户管理员与超级管理员，是按模型目录价格的
    内部估算，不是供应商账单、不能用于结算；不同币种分列不相加；没有估算费用的请求计入 `unpriced_request_count`（不是 0）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LlmUsageOverview]]
     """


    kwargs = _get_kwargs(
        from_=from_,
to=to,
tz=tz,
project_id=project_id,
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
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LlmUsageOverview]]:
    """ LLM 用量总览

     当前租户一段日期内的 LLM 请求总览：合计与按天（按 `tz` 划分，没有请求的日期为 0）的请求数、失败 / 拒绝 / 中止数、
    Token 与平均耗时（M6 L 阶段 3，plan-model-gateway-plugins.md §5.4、§11 第 5、7 项）。数据来自按小时汇总的账本，
    最近一小时可能尚未汇总。范围：租户管理员与审计员（只读）看全租户；项目管理员只看所管理的项目；其他成员 403（用
    `getMyLlmUsage` 看自己的用量）。估算费用（`cost`、`total_cost`）只返回给租户管理员与超级管理员，是按模型目录价格的
    内部估算，不是供应商账单、不能用于结算；不同币种分列不相加；没有估算费用的请求计入 `unpriced_request_count`（不是 0）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LlmUsageOverview]
     """


    return (await asyncio_detailed(
        client=client,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
