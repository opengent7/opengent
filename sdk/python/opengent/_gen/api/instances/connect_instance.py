from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.connect_response import ConnectResponse
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    instance: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:connect".format(instance=instance,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ConnectResponse, ErrorBody]]:
    if response.status_code == 200:
        response_200 = ConnectResponse.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ConnectResponse, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ConnectResponse, ErrorBody]]:
    """ 连接实例

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    只有实例所有者可以调用（管理员调用他人实例返回 `PERMISSION_DENIED`，需求文档 §3.2）；服务账号与个人 API Token
    不能调用（`PERMISSION_DENIED`）。经实例内 Runtime Agent
    签发一次性配对凭据（12 项成员权限），返回实例地址与 T3 的配对链接；客户端经 Gateway 向 T3 兑换会话。
    配对凭据只出现在响应中，不写日志与审计。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INSTANCE_WAKING`（启动中，稍后重试）、`INSTANCE_STOPPED`、
    `INVALID_STATE`、`INSTANCE_UNAVAILABLE`（实例未能签发凭据）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ConnectResponse, ErrorBody]]
     """


    kwargs = _get_kwargs(
        instance=instance,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ConnectResponse, ErrorBody]]:
    """ 连接实例

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    只有实例所有者可以调用（管理员调用他人实例返回 `PERMISSION_DENIED`，需求文档 §3.2）；服务账号与个人 API Token
    不能调用（`PERMISSION_DENIED`）。经实例内 Runtime Agent
    签发一次性配对凭据（12 项成员权限），返回实例地址与 T3 的配对链接；客户端经 Gateway 向 T3 兑换会话。
    配对凭据只出现在响应中，不写日志与审计。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INSTANCE_WAKING`（启动中，稍后重试）、`INSTANCE_STOPPED`、
    `INVALID_STATE`、`INSTANCE_UNAVAILABLE`（实例未能签发凭据）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ConnectResponse, ErrorBody]
     """


    return sync_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ConnectResponse, ErrorBody]]:
    """ 连接实例

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    只有实例所有者可以调用（管理员调用他人实例返回 `PERMISSION_DENIED`，需求文档 §3.2）；服务账号与个人 API Token
    不能调用（`PERMISSION_DENIED`）。经实例内 Runtime Agent
    签发一次性配对凭据（12 项成员权限），返回实例地址与 T3 的配对链接；客户端经 Gateway 向 T3 兑换会话。
    配对凭据只出现在响应中，不写日志与审计。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INSTANCE_WAKING`（启动中，稍后重试）、`INSTANCE_STOPPED`、
    `INVALID_STATE`、`INSTANCE_UNAVAILABLE`（实例未能签发凭据）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ConnectResponse, ErrorBody]]
     """


    kwargs = _get_kwargs(
        instance=instance,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ConnectResponse, ErrorBody]]:
    """ 连接实例

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    只有实例所有者可以调用（管理员调用他人实例返回 `PERMISSION_DENIED`，需求文档 §3.2）；服务账号与个人 API Token
    不能调用（`PERMISSION_DENIED`）。经实例内 Runtime Agent
    签发一次性配对凭据（12 项成员权限），返回实例地址与 T3 的配对链接；客户端经 Gateway 向 T3 兑换会话。
    配对凭据只出现在响应中，不写日志与审计。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INSTANCE_WAKING`（启动中，稍后重试）、`INSTANCE_STOPPED`、
    `INVALID_STATE`、`INSTANCE_UNAVAILABLE`（实例未能签发凭据）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ConnectResponse, ErrorBody]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
