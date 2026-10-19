from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.oidc_verification_response import OIDCVerificationResponse
from ...models.oidc_verification_token_request import OIDCVerificationTokenRequest
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: OIDCVerificationTokenRequest,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}


    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/auth/oidc:verify",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, OIDCVerificationResponse]]:
    if response.status_code == 200:
        response_200 = OIDCVerificationResponse.from_dict(response.json())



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

    if response.status_code == 429:
        response_429 = ErrorBody.from_dict(response.json())



        return response_429

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, OIDCVerificationResponse]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: OIDCVerificationTokenRequest,

) -> Response[Union[ErrorBody, OIDCVerificationResponse]]:
    """ 验证邮箱并绑定单点登录身份

     需要邮箱证明的首次 SSO 登录需验证独立邮件中的一次性令牌；令牌 10 分钟有效且只能使用一次。超级管理员不能绑定租户 SSO。
    验证、身份绑定、成员同步与登录会话在同一事务完成；临时服务错误不消耗令牌，可在有效期内重试。
    成功后按服务端保存并校验的 `return_to` 返回原站内页面。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`、`INVALID_ARGUMENT`。

    Args:
        body (OIDCVerificationTokenRequest): 单点登录邮箱验证邮件中的一次性令牌（`ogv_` 前缀）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, OIDCVerificationResponse]]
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
    body: OIDCVerificationTokenRequest,

) -> Optional[Union[ErrorBody, OIDCVerificationResponse]]:
    """ 验证邮箱并绑定单点登录身份

     需要邮箱证明的首次 SSO 登录需验证独立邮件中的一次性令牌；令牌 10 分钟有效且只能使用一次。超级管理员不能绑定租户 SSO。
    验证、身份绑定、成员同步与登录会话在同一事务完成；临时服务错误不消耗令牌，可在有效期内重试。
    成功后按服务端保存并校验的 `return_to` 返回原站内页面。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`、`INVALID_ARGUMENT`。

    Args:
        body (OIDCVerificationTokenRequest): 单点登录邮箱验证邮件中的一次性令牌（`ogv_` 前缀）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, OIDCVerificationResponse]
     """


    return sync_detailed(
        client=client,
body=body,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: OIDCVerificationTokenRequest,

) -> Response[Union[ErrorBody, OIDCVerificationResponse]]:
    """ 验证邮箱并绑定单点登录身份

     需要邮箱证明的首次 SSO 登录需验证独立邮件中的一次性令牌；令牌 10 分钟有效且只能使用一次。超级管理员不能绑定租户 SSO。
    验证、身份绑定、成员同步与登录会话在同一事务完成；临时服务错误不消耗令牌，可在有效期内重试。
    成功后按服务端保存并校验的 `return_to` 返回原站内页面。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`、`INVALID_ARGUMENT`。

    Args:
        body (OIDCVerificationTokenRequest): 单点登录邮箱验证邮件中的一次性令牌（`ogv_` 前缀）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, OIDCVerificationResponse]]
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
    body: OIDCVerificationTokenRequest,

) -> Optional[Union[ErrorBody, OIDCVerificationResponse]]:
    """ 验证邮箱并绑定单点登录身份

     需要邮箱证明的首次 SSO 登录需验证独立邮件中的一次性令牌；令牌 10 分钟有效且只能使用一次。超级管理员不能绑定租户 SSO。
    验证、身份绑定、成员同步与登录会话在同一事务完成；临时服务错误不消耗令牌，可在有效期内重试。
    成功后按服务端保存并校验的 `return_to` 返回原站内页面。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`、`INVALID_ARGUMENT`。

    Args:
        body (OIDCVerificationTokenRequest): 单点登录邮箱验证邮件中的一次性令牌（`ogv_` 前缀）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, OIDCVerificationResponse]
     """


    return (await asyncio_detailed(
        client=client,
body=body,

    )).parsed
