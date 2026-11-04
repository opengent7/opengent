from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.registration_token import RegistrationToken
from ...types import UNSET, Response


def _get_kwargs(
    target: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/targets/{target}/registration-tokens".format(target=target,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RegistrationToken]]:
    if response.status_code == 201:
        response_201 = RegistrationToken.from_dict(response.json())



        return response_201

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RegistrationToken]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, RegistrationToken]]:
    """ 生成注册令牌与安装命令

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    租户管理员可为管理员机器签发；成员在开关开启时只能为自己的 SSH 机器签发，开关关闭时拒绝新令牌。令牌只能使用一次，默认 24 小时有效，只在本响应中返回。安装命令中包含平台 CA 指纹，
    节点据此在注册前校验平台身份。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`（平台未启用节点接入）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RegistrationToken]]
     """


    kwargs = _get_kwargs(
        target=target,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, RegistrationToken]]:
    """ 生成注册令牌与安装命令

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    租户管理员可为管理员机器签发；成员在开关开启时只能为自己的 SSH 机器签发，开关关闭时拒绝新令牌。令牌只能使用一次，默认 24 小时有效，只在本响应中返回。安装命令中包含平台 CA 指纹，
    节点据此在注册前校验平台身份。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`（平台未启用节点接入）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RegistrationToken]
     """


    return sync_detailed(
        target=target,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, RegistrationToken]]:
    """ 生成注册令牌与安装命令

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    租户管理员可为管理员机器签发；成员在开关开启时只能为自己的 SSH 机器签发，开关关闭时拒绝新令牌。令牌只能使用一次，默认 24 小时有效，只在本响应中返回。安装命令中包含平台 CA 指纹，
    节点据此在注册前校验平台身份。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`（平台未启用节点接入）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RegistrationToken]]
     """


    kwargs = _get_kwargs(
        target=target,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, RegistrationToken]]:
    """ 生成注册令牌与安装命令

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    租户管理员可为管理员机器签发；成员在开关开启时只能为自己的 SSH 机器签发，开关关闭时拒绝新令牌。令牌只能使用一次，默认 24 小时有效，只在本响应中返回。安装命令中包含平台 CA 指纹，
    节点据此在注册前校验平台身份。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`（平台未启用节点接入）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RegistrationToken]
     """


    return (await asyncio_detailed(
        target=target,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
