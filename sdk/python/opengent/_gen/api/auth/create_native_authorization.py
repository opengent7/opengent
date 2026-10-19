from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.native_authorization import NativeAuthorization
from ...models.native_authorization_request import NativeAuthorizationRequest
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: NativeAuthorizationRequest,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}


    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/auth/native/authorizations",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, NativeAuthorization]]:
    if response.status_code == 201:
        response_201 = NativeAuthorization.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, NativeAuthorization]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: NativeAuthorizationRequest,

) -> Response[Union[ErrorBody, NativeAuthorization]]:
    """ 为桌面端签发一次性授权码

     桌面端登录（OAuth 2.0 原生应用授权码 + PKCE，RFC 8252 / 7636）的第二步：用户在系统浏览器中登录平台后，
    页面以当前登录身份调用本接口，取得一次性授权码与跳回客户端的地址（`redirect_url` = `redirect_uri?code=…&state=…`）。
    授权码 2 分钟内有效，只能兑换一次，并绑定 `code_challenge`（只支持 `S256`）与 `redirect_uri`；
    `redirect_uri` 必须在平台配置 `auth.native_redirect_uris` 中（默认 `opengent://auth/callback`）。
    错误码：`UNAUTHENTICATED`、`PASSWORD_CHANGE_REQUIRED`、`INVALID_ARGUMENT`。

    Args:
        body (NativeAuthorizationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, NativeAuthorization]]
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
    body: NativeAuthorizationRequest,

) -> Optional[Union[ErrorBody, NativeAuthorization]]:
    """ 为桌面端签发一次性授权码

     桌面端登录（OAuth 2.0 原生应用授权码 + PKCE，RFC 8252 / 7636）的第二步：用户在系统浏览器中登录平台后，
    页面以当前登录身份调用本接口，取得一次性授权码与跳回客户端的地址（`redirect_url` = `redirect_uri?code=…&state=…`）。
    授权码 2 分钟内有效，只能兑换一次，并绑定 `code_challenge`（只支持 `S256`）与 `redirect_uri`；
    `redirect_uri` 必须在平台配置 `auth.native_redirect_uris` 中（默认 `opengent://auth/callback`）。
    错误码：`UNAUTHENTICATED`、`PASSWORD_CHANGE_REQUIRED`、`INVALID_ARGUMENT`。

    Args:
        body (NativeAuthorizationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, NativeAuthorization]
     """


    return sync_detailed(
        client=client,
body=body,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: NativeAuthorizationRequest,

) -> Response[Union[ErrorBody, NativeAuthorization]]:
    """ 为桌面端签发一次性授权码

     桌面端登录（OAuth 2.0 原生应用授权码 + PKCE，RFC 8252 / 7636）的第二步：用户在系统浏览器中登录平台后，
    页面以当前登录身份调用本接口，取得一次性授权码与跳回客户端的地址（`redirect_url` = `redirect_uri?code=…&state=…`）。
    授权码 2 分钟内有效，只能兑换一次，并绑定 `code_challenge`（只支持 `S256`）与 `redirect_uri`；
    `redirect_uri` 必须在平台配置 `auth.native_redirect_uris` 中（默认 `opengent://auth/callback`）。
    错误码：`UNAUTHENTICATED`、`PASSWORD_CHANGE_REQUIRED`、`INVALID_ARGUMENT`。

    Args:
        body (NativeAuthorizationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, NativeAuthorization]]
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
    body: NativeAuthorizationRequest,

) -> Optional[Union[ErrorBody, NativeAuthorization]]:
    """ 为桌面端签发一次性授权码

     桌面端登录（OAuth 2.0 原生应用授权码 + PKCE，RFC 8252 / 7636）的第二步：用户在系统浏览器中登录平台后，
    页面以当前登录身份调用本接口，取得一次性授权码与跳回客户端的地址（`redirect_url` = `redirect_uri?code=…&state=…`）。
    授权码 2 分钟内有效，只能兑换一次，并绑定 `code_challenge`（只支持 `S256`）与 `redirect_uri`；
    `redirect_uri` 必须在平台配置 `auth.native_redirect_uris` 中（默认 `opengent://auth/callback`）。
    错误码：`UNAUTHENTICATED`、`PASSWORD_CHANGE_REQUIRED`、`INVALID_ARGUMENT`。

    Args:
        body (NativeAuthorizationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, NativeAuthorization]
     """


    return (await asyncio_detailed(
        client=client,
body=body,

    )).parsed
