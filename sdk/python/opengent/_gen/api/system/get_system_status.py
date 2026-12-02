from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.system_status import SystemStatus
from ...types import UNSET, Response


def _get_kwargs(
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/system-status",
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SystemStatus]]:
    if response.status_code == 200:
        response_200 = SystemStatus.from_dict(response.json())



        return response_200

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SystemStatus]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, SystemStatus]]:
    """ 租户概览的系统状态

     租户管理员（含进入租户视图的超级管理员），带 `X-OpenGent-Tenant`。严格按当前租户边界汇总平台服务与本租户相关组件状态，供租户概览页展示（PRD §10.2.1）。
    始终只返回隔离后的平台服务汇总项 `platform`（汇总数据库连通性与任务队列心跳，不在租户区暴露平台底层组件明细）及本租户相关的 `targets`（按节点心跳与目标校验计算）、
    `model_gateway`（按部署开关与插件目录启动完整性检查）、`egress`（按本租户自有节点上报的防火墙健康状态）；平台底层基础设施组件明细由超级管理员专属的
    `GET /platform/overview` 返回。不返回内部错误文本或地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户不存在或无权访问）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SystemStatus]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, SystemStatus]]:
    """ 租户概览的系统状态

     租户管理员（含进入租户视图的超级管理员），带 `X-OpenGent-Tenant`。严格按当前租户边界汇总平台服务与本租户相关组件状态，供租户概览页展示（PRD §10.2.1）。
    始终只返回隔离后的平台服务汇总项 `platform`（汇总数据库连通性与任务队列心跳，不在租户区暴露平台底层组件明细）及本租户相关的 `targets`（按节点心跳与目标校验计算）、
    `model_gateway`（按部署开关与插件目录启动完整性检查）、`egress`（按本租户自有节点上报的防火墙健康状态）；平台底层基础设施组件明细由超级管理员专属的
    `GET /platform/overview` 返回。不返回内部错误文本或地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户不存在或无权访问）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SystemStatus]
     """


    return sync_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, SystemStatus]]:
    """ 租户概览的系统状态

     租户管理员（含进入租户视图的超级管理员），带 `X-OpenGent-Tenant`。严格按当前租户边界汇总平台服务与本租户相关组件状态，供租户概览页展示（PRD §10.2.1）。
    始终只返回隔离后的平台服务汇总项 `platform`（汇总数据库连通性与任务队列心跳，不在租户区暴露平台底层组件明细）及本租户相关的 `targets`（按节点心跳与目标校验计算）、
    `model_gateway`（按部署开关与插件目录启动完整性检查）、`egress`（按本租户自有节点上报的防火墙健康状态）；平台底层基础设施组件明细由超级管理员专属的
    `GET /platform/overview` 返回。不返回内部错误文本或地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户不存在或无权访问）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SystemStatus]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, SystemStatus]]:
    """ 租户概览的系统状态

     租户管理员（含进入租户视图的超级管理员），带 `X-OpenGent-Tenant`。严格按当前租户边界汇总平台服务与本租户相关组件状态，供租户概览页展示（PRD §10.2.1）。
    始终只返回隔离后的平台服务汇总项 `platform`（汇总数据库连通性与任务队列心跳，不在租户区暴露平台底层组件明细）及本租户相关的 `targets`（按节点心跳与目标校验计算）、
    `model_gateway`（按部署开关与插件目录启动完整性检查）、`egress`（按本租户自有节点上报的防火墙健康状态）；平台底层基础设施组件明细由超级管理员专属的
    `GET /platform/overview` 返回。不返回内部错误文本或地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户不存在或无权访问）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SystemStatus]
     """


    return (await asyncio_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
