import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.get_llm_usage_report_group_by import GetLlmUsageReportGroupBy
from ...models.llm_usage_report import LlmUsageReport
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    group_by: GetLlmUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    json_group_by = group_by.value
    params["group_by"] = json_group_by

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

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/usage/llm/report",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, LlmUsageReport]]:
    if response.status_code == 200:
        response_200 = LlmUsageReport.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, LlmUsageReport]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    group_by: GetLlmUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LlmUsageReport]]:
    """ LLM 用量报表

     按成员、项目、供应商（模型网关连接或单连接模型供应商）、模型（请求的模型名）、路由组或日期汇总一段日期内的 LLM 请求，
    按请求数降序（日期升序）。没有供应商 / 模型 / 路由组的请求（例如未路由的拒绝、代换路径没有路由组）的 `key` 为空字符串。
    不含账户维度，不返回外部账户标识。范围与费用可见性同 `getLlmUsageOverview`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        group_by (GetLlmUsageReportGroupBy): `provider` 为模型网关连接或单连接模型供应商；`model` 为请求的模型名；`day` 按
            `tz` 划分日期
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LlmUsageReport]]
     """


    kwargs = _get_kwargs(
        group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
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
    group_by: GetLlmUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LlmUsageReport]]:
    """ LLM 用量报表

     按成员、项目、供应商（模型网关连接或单连接模型供应商）、模型（请求的模型名）、路由组或日期汇总一段日期内的 LLM 请求，
    按请求数降序（日期升序）。没有供应商 / 模型 / 路由组的请求（例如未路由的拒绝、代换路径没有路由组）的 `key` 为空字符串。
    不含账户维度，不返回外部账户标识。范围与费用可见性同 `getLlmUsageOverview`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        group_by (GetLlmUsageReportGroupBy): `provider` 为模型网关连接或单连接模型供应商；`model` 为请求的模型名；`day` 按
            `tz` 划分日期
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LlmUsageReport]
     """


    return sync_detailed(
        client=client,
group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    group_by: GetLlmUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, LlmUsageReport]]:
    """ LLM 用量报表

     按成员、项目、供应商（模型网关连接或单连接模型供应商）、模型（请求的模型名）、路由组或日期汇总一段日期内的 LLM 请求，
    按请求数降序（日期升序）。没有供应商 / 模型 / 路由组的请求（例如未路由的拒绝、代换路径没有路由组）的 `key` 为空字符串。
    不含账户维度，不返回外部账户标识。范围与费用可见性同 `getLlmUsageOverview`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        group_by (GetLlmUsageReportGroupBy): `provider` 为模型网关连接或单连接模型供应商；`model` 为请求的模型名；`day` 按
            `tz` 划分日期
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, LlmUsageReport]]
     """


    kwargs = _get_kwargs(
        group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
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
    group_by: GetLlmUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, LlmUsageReport]]:
    """ LLM 用量报表

     按成员、项目、供应商（模型网关连接或单连接模型供应商）、模型（请求的模型名）、路由组或日期汇总一段日期内的 LLM 请求，
    按请求数降序（日期升序）。没有供应商 / 模型 / 路由组的请求（例如未路由的拒绝、代换路径没有路由组）的 `key` 为空字符串。
    不含账户维度，不返回外部账户标识。范围与费用可见性同 `getLlmUsageOverview`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        group_by (GetLlmUsageReportGroupBy): `provider` 为模型网关连接或单连接模型供应商；`model` 为请求的模型名；`day` 按
            `tz` 划分日期
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, LlmUsageReport]
     """


    return (await asyncio_detailed(
        client=client,
group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
