from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.native_token_request import NativeTokenRequest
from ...models.token_response import TokenResponse
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: NativeTokenRequest,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}


    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/auth/native/token",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TokenResponse]]:
    if response.status_code == 200:
        response_200 = TokenResponse.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, TokenResponse]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: NativeTokenRequest,

) -> Response[Union[ErrorBody, TokenResponse]]:
    """ 桌面端用授权码换取令牌

     桌面端登录的第三步：用一次性授权码与 PKCE `code_verifier` 换取 Access Token 与 Refresh Token（总是在响应体中返回，
    由桌面端存入系统钥匙串），每次兑换开始一次新的登录会话。授权码无效、过期、已兑换，或 `code_verifier`、`redirect_uri`
    不匹配时一律返回 `UNAUTHENTICATED`；已兑换的授权码再次出现时，吊销它此前开始的登录会话。同一来源 IP 另有速率限制。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`、`INVALID_ARGUMENT`。

    Args:
        body (NativeTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TokenResponse]]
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
    body: NativeTokenRequest,

) -> Optional[Union[ErrorBody, TokenResponse]]:
    """ 桌面端用授权码换取令牌

     桌面端登录的第三步：用一次性授权码与 PKCE `code_verifier` 换取 Access Token 与 Refresh Token（总是在响应体中返回，
    由桌面端存入系统钥匙串），每次兑换开始一次新的登录会话。授权码无效、过期、已兑换，或 `code_verifier`、`redirect_uri`
    不匹配时一律返回 `UNAUTHENTICATED`；已兑换的授权码再次出现时，吊销它此前开始的登录会话。同一来源 IP 另有速率限制。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`、`INVALID_ARGUMENT`。

    Args:
        body (NativeTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TokenResponse]
     """


    return sync_detailed(
        client=client,
body=body,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: NativeTokenRequest,

) -> Response[Union[ErrorBody, TokenResponse]]:
    """ 桌面端用授权码换取令牌

     桌面端登录的第三步：用一次性授权码与 PKCE `code_verifier` 换取 Access Token 与 Refresh Token（总是在响应体中返回，
    由桌面端存入系统钥匙串），每次兑换开始一次新的登录会话。授权码无效、过期、已兑换，或 `code_verifier`、`redirect_uri`
    不匹配时一律返回 `UNAUTHENTICATED`；已兑换的授权码再次出现时，吊销它此前开始的登录会话。同一来源 IP 另有速率限制。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`、`INVALID_ARGUMENT`。

    Args:
        body (NativeTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TokenResponse]]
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
    body: NativeTokenRequest,

) -> Optional[Union[ErrorBody, TokenResponse]]:
    """ 桌面端用授权码换取令牌

     桌面端登录的第三步：用一次性授权码与 PKCE `code_verifier` 换取 Access Token 与 Refresh Token（总是在响应体中返回，
    由桌面端存入系统钥匙串），每次兑换开始一次新的登录会话。授权码无效、过期、已兑换，或 `code_verifier`、`redirect_uri`
    不匹配时一律返回 `UNAUTHENTICATED`；已兑换的授权码再次出现时，吊销它此前开始的登录会话。同一来源 IP 另有速率限制。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`、`INVALID_ARGUMENT`。

    Args:
        body (NativeTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TokenResponse]
     """


    return (await asyncio_detailed(
        client=client,
body=body,

    )).parsed
