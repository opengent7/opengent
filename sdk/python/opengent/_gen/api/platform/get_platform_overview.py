from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.platform_overview import PlatformOverview
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = 'UTC',

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["days"] = days

    params["tz"] = tz


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/overview",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, PlatformOverview]]:
    if response.status_code == 200:
        response_200 = PlatformOverview.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, PlatformOverview]]:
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
    tz: Union[Unset, str] = 'UTC',

) -> Response[Union[ErrorBody, PlatformOverview]]:
    """ 平台概览统计与组件状态

     超级管理员跨租户只读聚合统计（PRD §10.2.14）：返回全平台租户、项目、用户、实例状态与运行计算占用、执行目标与资源池就绪数、
    近 `days` 天跨租户运行趋势与唤醒统计、实例与资源占用靠前的租户排行，以及平台底层组件状态明细（数据库、任务队列、隧道网关、
    模型网关、对象存储、内置镜像仓库、镜像构建服务与平台资源池）。
    只返回聚合统计与租户级概览数字，不含用户邮箱、会话或实例内容，不写跨租户列表查询审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        days (Union[Unset, int]):  Default: 7.
        tz (Union[Unset, str]):  Default: 'UTC'.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PlatformOverview]]
     """


    kwargs = _get_kwargs(
        days=days,
tz=tz,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = 'UTC',

) -> Optional[Union[ErrorBody, PlatformOverview]]:
    """ 平台概览统计与组件状态

     超级管理员跨租户只读聚合统计（PRD §10.2.14）：返回全平台租户、项目、用户、实例状态与运行计算占用、执行目标与资源池就绪数、
    近 `days` 天跨租户运行趋势与唤醒统计、实例与资源占用靠前的租户排行，以及平台底层组件状态明细（数据库、任务队列、隧道网关、
    模型网关、对象存储、内置镜像仓库、镜像构建服务与平台资源池）。
    只返回聚合统计与租户级概览数字，不含用户邮箱、会话或实例内容，不写跨租户列表查询审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        days (Union[Unset, int]):  Default: 7.
        tz (Union[Unset, str]):  Default: 'UTC'.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PlatformOverview]
     """


    return sync_detailed(
        client=client,
days=days,
tz=tz,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = 'UTC',

) -> Response[Union[ErrorBody, PlatformOverview]]:
    """ 平台概览统计与组件状态

     超级管理员跨租户只读聚合统计（PRD §10.2.14）：返回全平台租户、项目、用户、实例状态与运行计算占用、执行目标与资源池就绪数、
    近 `days` 天跨租户运行趋势与唤醒统计、实例与资源占用靠前的租户排行，以及平台底层组件状态明细（数据库、任务队列、隧道网关、
    模型网关、对象存储、内置镜像仓库、镜像构建服务与平台资源池）。
    只返回聚合统计与租户级概览数字，不含用户邮箱、会话或实例内容，不写跨租户列表查询审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        days (Union[Unset, int]):  Default: 7.
        tz (Union[Unset, str]):  Default: 'UTC'.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PlatformOverview]]
     """


    kwargs = _get_kwargs(
        days=days,
tz=tz,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    days: Union[Unset, int] = 7,
    tz: Union[Unset, str] = 'UTC',

) -> Optional[Union[ErrorBody, PlatformOverview]]:
    """ 平台概览统计与组件状态

     超级管理员跨租户只读聚合统计（PRD §10.2.14）：返回全平台租户、项目、用户、实例状态与运行计算占用、执行目标与资源池就绪数、
    近 `days` 天跨租户运行趋势与唤醒统计、实例与资源占用靠前的租户排行，以及平台底层组件状态明细（数据库、任务队列、隧道网关、
    模型网关、对象存储、内置镜像仓库、镜像构建服务与平台资源池）。
    只返回聚合统计与租户级概览数字，不含用户邮箱、会话或实例内容，不写跨租户列表查询审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        days (Union[Unset, int]):  Default: 7.
        tz (Union[Unset, str]):  Default: 'UTC'.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PlatformOverview]
     """


    return (await asyncio_detailed(
        client=client,
days=days,
tz=tz,

    )).parsed
