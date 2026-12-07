from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_route_group_health import ModelRouteGroupHealth
from ...types import UNSET, Response


def _get_kwargs(
    route_group: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-route-groups/{route_group}/health".format(route_group=route_group,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelRouteGroupHealth]]:
    if response.status_code == 200:
        response_200 = ModelRouteGroupHealth.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelRouteGroupHealth]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    route_group: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelRouteGroupHealth]]:
    """ 路由组成员与账户实时健康状态

     租户管理员（`model_route_group.manage`）。读取已发布路由组当前发布版本中各成员与账户的实时运行态（经 Gateway 内部 mTLS 通道读取当前
    Gateway 实例的租户隔离内存状态，D-125）：包括冷却范围/原因/剩余秒数、首内容耗时（TTFT EMA）、输出速率（TPS EMA）、在途并发/排队数、
    近 60 秒 RPM、衰减 Token 计数、限流沉底与 drain 游标位置。严格遵守 D-076 红线：仅返回固定枚举与数值元数据，不含上游错误正文、凭据或
    会话内容。未发布路由组直接返回空成员列表；Gateway 不可达时返回 `gateway_reachable: false` 并保留静态配置与停用诊断。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelRouteGroupHealth]]
     """


    kwargs = _get_kwargs(
        route_group=route_group,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    route_group: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelRouteGroupHealth]]:
    """ 路由组成员与账户实时健康状态

     租户管理员（`model_route_group.manage`）。读取已发布路由组当前发布版本中各成员与账户的实时运行态（经 Gateway 内部 mTLS 通道读取当前
    Gateway 实例的租户隔离内存状态，D-125）：包括冷却范围/原因/剩余秒数、首内容耗时（TTFT EMA）、输出速率（TPS EMA）、在途并发/排队数、
    近 60 秒 RPM、衰减 Token 计数、限流沉底与 drain 游标位置。严格遵守 D-076 红线：仅返回固定枚举与数值元数据，不含上游错误正文、凭据或
    会话内容。未发布路由组直接返回空成员列表；Gateway 不可达时返回 `gateway_reachable: false` 并保留静态配置与停用诊断。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelRouteGroupHealth]
     """


    return sync_detailed(
        route_group=route_group,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    route_group: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelRouteGroupHealth]]:
    """ 路由组成员与账户实时健康状态

     租户管理员（`model_route_group.manage`）。读取已发布路由组当前发布版本中各成员与账户的实时运行态（经 Gateway 内部 mTLS 通道读取当前
    Gateway 实例的租户隔离内存状态，D-125）：包括冷却范围/原因/剩余秒数、首内容耗时（TTFT EMA）、输出速率（TPS EMA）、在途并发/排队数、
    近 60 秒 RPM、衰减 Token 计数、限流沉底与 drain 游标位置。严格遵守 D-076 红线：仅返回固定枚举与数值元数据，不含上游错误正文、凭据或
    会话内容。未发布路由组直接返回空成员列表；Gateway 不可达时返回 `gateway_reachable: false` 并保留静态配置与停用诊断。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelRouteGroupHealth]]
     """


    kwargs = _get_kwargs(
        route_group=route_group,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    route_group: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelRouteGroupHealth]]:
    """ 路由组成员与账户实时健康状态

     租户管理员（`model_route_group.manage`）。读取已发布路由组当前发布版本中各成员与账户的实时运行态（经 Gateway 内部 mTLS 通道读取当前
    Gateway 实例的租户隔离内存状态，D-125）：包括冷却范围/原因/剩余秒数、首内容耗时（TTFT EMA）、输出速率（TPS EMA）、在途并发/排队数、
    近 60 秒 RPM、衰减 Token 计数、限流沉底与 drain 游标位置。严格遵守 D-076 红线：仅返回固定枚举与数值元数据，不含上游错误正文、凭据或
    会话内容。未发布路由组直接返回空成员列表；Gateway 不可达时返回 `gateway_reachable: false` 并保留静态配置与停用诊断。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelRouteGroupHealth]
     """


    return (await asyncio_detailed(
        route_group=route_group,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
