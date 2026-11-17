from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.refresh_request import RefreshRequest
from ...models.token_response import TokenResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: RefreshRequest,
    field_host_og_refresh: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}


    cookies = {}
    if field_host_og_refresh is not UNSET:
        cookies["__Host-og_refresh"] = field_host_og_refresh



    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/auth/refresh",
        "cookies": cookies,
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
    body: RefreshRequest,
    field_host_og_refresh: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TokenResponse]]:
    """ 刷新令牌

     用 Refresh Token 换取新的 Access Token，同时轮换 Refresh Token（旧令牌立即失效）。
    令牌取自请求体的 `refresh_token`，缺省时取 Cookie `__Host-og_refresh`；新令牌按原方式下发。
    已轮换的旧令牌被再次使用时视为泄露，整个登录会话被吊销。
    格式错误或不存在的令牌按来源 IP 限流（与登录共用速率配置），超过后返回 `RATE_LIMITED` 且不再写审计。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`。

    Args:
        field_host_og_refresh (Union[Unset, str]):
        body (RefreshRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TokenResponse]]
     """


    kwargs = _get_kwargs(
        body=body,
field_host_og_refresh=field_host_og_refresh,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RefreshRequest,
    field_host_og_refresh: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TokenResponse]]:
    """ 刷新令牌

     用 Refresh Token 换取新的 Access Token，同时轮换 Refresh Token（旧令牌立即失效）。
    令牌取自请求体的 `refresh_token`，缺省时取 Cookie `__Host-og_refresh`；新令牌按原方式下发。
    已轮换的旧令牌被再次使用时视为泄露，整个登录会话被吊销。
    格式错误或不存在的令牌按来源 IP 限流（与登录共用速率配置），超过后返回 `RATE_LIMITED` 且不再写审计。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`。

    Args:
        field_host_og_refresh (Union[Unset, str]):
        body (RefreshRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TokenResponse]
     """


    return sync_detailed(
        client=client,
body=body,
field_host_og_refresh=field_host_og_refresh,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RefreshRequest,
    field_host_og_refresh: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TokenResponse]]:
    """ 刷新令牌

     用 Refresh Token 换取新的 Access Token，同时轮换 Refresh Token（旧令牌立即失效）。
    令牌取自请求体的 `refresh_token`，缺省时取 Cookie `__Host-og_refresh`；新令牌按原方式下发。
    已轮换的旧令牌被再次使用时视为泄露，整个登录会话被吊销。
    格式错误或不存在的令牌按来源 IP 限流（与登录共用速率配置），超过后返回 `RATE_LIMITED` 且不再写审计。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`。

    Args:
        field_host_og_refresh (Union[Unset, str]):
        body (RefreshRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TokenResponse]]
     """


    kwargs = _get_kwargs(
        body=body,
field_host_og_refresh=field_host_og_refresh,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RefreshRequest,
    field_host_og_refresh: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TokenResponse]]:
    """ 刷新令牌

     用 Refresh Token 换取新的 Access Token，同时轮换 Refresh Token（旧令牌立即失效）。
    令牌取自请求体的 `refresh_token`，缺省时取 Cookie `__Host-og_refresh`；新令牌按原方式下发。
    已轮换的旧令牌被再次使用时视为泄露，整个登录会话被吊销。
    格式错误或不存在的令牌按来源 IP 限流（与登录共用速率配置），超过后返回 `RATE_LIMITED` 且不再写审计。
    错误码：`UNAUTHENTICATED`、`ACCOUNT_DISABLED`、`RATE_LIMITED`。

    Args:
        field_host_og_refresh (Union[Unset, str]):
        body (RefreshRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TokenResponse]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
field_host_og_refresh=field_host_og_refresh,

    )).parsed
