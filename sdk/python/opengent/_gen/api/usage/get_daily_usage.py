from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.daily_usage_list import DailyUsageList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["days"] = days

    params["tz"] = tz

    params["project_id"] = project_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/usage/daily",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[DailyUsageList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = DailyUsageList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[DailyUsageList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[DailyUsageList, ErrorBody]]:
    """ 每日用量

     当前租户最近 `days` 天按天汇总的用量（按 `tz` 时区划分日期，缺省 UTC），没有用量的日期返回 0。供 Admin Web 概览的
    趋势图使用（需求文档 §10.2.1、§6.9）；数据来自按小时汇总的用量记录，最近一小时可能尚未汇总。租户管理员。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        days (Union[Unset, int]):  Default: 7.
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DailyUsageList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        days=days,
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
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[DailyUsageList, ErrorBody]]:
    """ 每日用量

     当前租户最近 `days` 天按天汇总的用量（按 `tz` 时区划分日期，缺省 UTC），没有用量的日期返回 0。供 Admin Web 概览的
    趋势图使用（需求文档 §10.2.1、§6.9）；数据来自按小时汇总的用量记录，最近一小时可能尚未汇总。租户管理员。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        days (Union[Unset, int]):  Default: 7.
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DailyUsageList, ErrorBody]
     """


    return sync_detailed(
        client=client,
days=days,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[DailyUsageList, ErrorBody]]:
    """ 每日用量

     当前租户最近 `days` 天按天汇总的用量（按 `tz` 时区划分日期，缺省 UTC），没有用量的日期返回 0。供 Admin Web 概览的
    趋势图使用（需求文档 §10.2.1、§6.9）；数据来自按小时汇总的用量记录，最近一小时可能尚未汇总。租户管理员。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        days (Union[Unset, int]):  Default: 7.
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DailyUsageList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        days=days,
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
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[DailyUsageList, ErrorBody]]:
    """ 每日用量

     当前租户最近 `days` 天按天汇总的用量（按 `tz` 时区划分日期，缺省 UTC），没有用量的日期返回 0。供 Admin Web 概览的
    趋势图使用（需求文档 §10.2.1、§6.9）；数据来自按小时汇总的用量记录，最近一小时可能尚未汇总。租户管理员。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        days (Union[Unset, int]):  Default: 7.
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DailyUsageList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
days=days,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
