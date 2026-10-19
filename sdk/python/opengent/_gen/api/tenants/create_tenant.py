from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_tenant_request import CreateTenantRequest
from ...models.create_tenant_response import CreateTenantResponse
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: CreateTenantRequest,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}


    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/tenants",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CreateTenantResponse, ErrorBody]]:
    if response.status_code == 201:
        response_201 = CreateTenantResponse.from_dict(response.json())



        return response_201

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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CreateTenantResponse, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateTenantRequest,

) -> Response[Union[CreateTenantResponse, ErrorBody]]:
    """ 创建租户

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    超级管理员。同时指定首个租户管理员并自动创建 `default` 项目（需求文档 §6.8.2、§6.8.6）。
    首个管理员的邮箱尚未注册时创建本地账号，响应中一次性返回初始密码（首次登录后必须修改）；已注册时直接加入租户。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（slug 已被占用）、`NOT_FOUND`（套餐）。

    Args:
        body (CreateTenantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreateTenantResponse, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateTenantRequest,

) -> Optional[Union[CreateTenantResponse, ErrorBody]]:
    """ 创建租户

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    超级管理员。同时指定首个租户管理员并自动创建 `default` 项目（需求文档 §6.8.2、§6.8.6）。
    首个管理员的邮箱尚未注册时创建本地账号，响应中一次性返回初始密码（首次登录后必须修改）；已注册时直接加入租户。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（slug 已被占用）、`NOT_FOUND`（套餐）。

    Args:
        body (CreateTenantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreateTenantResponse, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateTenantRequest,

) -> Response[Union[CreateTenantResponse, ErrorBody]]:
    """ 创建租户

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    超级管理员。同时指定首个租户管理员并自动创建 `default` 项目（需求文档 §6.8.2、§6.8.6）。
    首个管理员的邮箱尚未注册时创建本地账号，响应中一次性返回初始密码（首次登录后必须修改）；已注册时直接加入租户。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（slug 已被占用）、`NOT_FOUND`（套餐）。

    Args:
        body (CreateTenantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreateTenantResponse, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateTenantRequest,

) -> Optional[Union[CreateTenantResponse, ErrorBody]]:
    """ 创建租户

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    超级管理员。同时指定首个租户管理员并自动创建 `default` 项目（需求文档 §6.8.2、§6.8.6）。
    首个管理员的邮箱尚未注册时创建本地账号，响应中一次性返回初始密码（首次登录后必须修改）；已注册时直接加入租户。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（slug 已被占用）、`NOT_FOUND`（套餐）。

    Args:
        body (CreateTenantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreateTenantResponse, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,

    )).parsed
