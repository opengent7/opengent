from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_api_token_request import CreateApiTokenRequest
from ...models.created_api_token import CreatedApiToken
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateApiTokenRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/me/api-tokens",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CreatedApiToken, ErrorBody]]:
    if response.status_code == 201:
        response_201 = CreatedApiToken.from_dict(response.json())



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

    if response.status_code == 422:
        response_422 = ErrorBody.from_dict(response.json())



        return response_422

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CreatedApiToken, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateApiTokenRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[CreatedApiToken, ErrorBody]]:
    """ 创建个人 API Token

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    个人 API Token（需求文档 §6.2，P1）供 CLI 与脚本以本人身份调用平台 API：`Authorization: Bearer ogt_...`，
    权限不超过本人在各租户中的角色，`scopes` 进一步限制：`read` 只能调用读取接口，`write` 可以调用全部接口。
    必须设置过期时间（1–365 天）。API Token 不能管理 API Token、修改密码或登录会话。每个用户最多 50 个有效 Token。
    错误码：`INVALID_ARGUMENT`、`QUOTA_EXCEEDED`、`UNAUTHENTICATED`、`PERMISSION_DENIED`（以 API Token 调用）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateApiTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreatedApiToken, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateApiTokenRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[CreatedApiToken, ErrorBody]]:
    """ 创建个人 API Token

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    个人 API Token（需求文档 §6.2，P1）供 CLI 与脚本以本人身份调用平台 API：`Authorization: Bearer ogt_...`，
    权限不超过本人在各租户中的角色，`scopes` 进一步限制：`read` 只能调用读取接口，`write` 可以调用全部接口。
    必须设置过期时间（1–365 天）。API Token 不能管理 API Token、修改密码或登录会话。每个用户最多 50 个有效 Token。
    错误码：`INVALID_ARGUMENT`、`QUOTA_EXCEEDED`、`UNAUTHENTICATED`、`PERMISSION_DENIED`（以 API Token 调用）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateApiTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreatedApiToken, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateApiTokenRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[CreatedApiToken, ErrorBody]]:
    """ 创建个人 API Token

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    个人 API Token（需求文档 §6.2，P1）供 CLI 与脚本以本人身份调用平台 API：`Authorization: Bearer ogt_...`，
    权限不超过本人在各租户中的角色，`scopes` 进一步限制：`read` 只能调用读取接口，`write` 可以调用全部接口。
    必须设置过期时间（1–365 天）。API Token 不能管理 API Token、修改密码或登录会话。每个用户最多 50 个有效 Token。
    错误码：`INVALID_ARGUMENT`、`QUOTA_EXCEEDED`、`UNAUTHENTICATED`、`PERMISSION_DENIED`（以 API Token 调用）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateApiTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreatedApiToken, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateApiTokenRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[CreatedApiToken, ErrorBody]]:
    """ 创建个人 API Token

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    个人 API Token（需求文档 §6.2，P1）供 CLI 与脚本以本人身份调用平台 API：`Authorization: Bearer ogt_...`，
    权限不超过本人在各租户中的角色，`scopes` 进一步限制：`read` 只能调用读取接口，`write` 可以调用全部接口。
    必须设置过期时间（1–365 天）。API Token 不能管理 API Token、修改密码或登录会话。每个用户最多 50 个有效 Token。
    错误码：`INVALID_ARGUMENT`、`QUOTA_EXCEEDED`、`UNAUTHENTICATED`、`PERMISSION_DENIED`（以 API Token 调用）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateApiTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreatedApiToken, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
