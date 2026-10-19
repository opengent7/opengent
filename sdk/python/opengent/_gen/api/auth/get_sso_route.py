from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.sso_route import SSORoute
from ...types import UNSET, Response


def _get_kwargs(
    *,
    email: str,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["email"] = email


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/auth/sso-route",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SSORoute]]:
    if response.status_code == 200:
        response_200 = SSORoute.from_dict(response.json())



        return response_200

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if response.status_code == 429:
        response_429 = ErrorBody.from_dict(response.json())



        return response_429

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SSORoute]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    email: str,

) -> Response[Union[ErrorBody, SSORoute]]:
    """ 按已验证邮箱域名查询租户 SSO 入口

     公开接口，按客户端 IP 限流。仅返回有效租户启用的 SSO。错误码：`NOT_FOUND`、`RATE_LIMITED`。

    Args:
        email (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SSORoute]]
     """


    kwargs = _get_kwargs(
        email=email,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    email: str,

) -> Optional[Union[ErrorBody, SSORoute]]:
    """ 按已验证邮箱域名查询租户 SSO 入口

     公开接口，按客户端 IP 限流。仅返回有效租户启用的 SSO。错误码：`NOT_FOUND`、`RATE_LIMITED`。

    Args:
        email (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SSORoute]
     """


    return sync_detailed(
        client=client,
email=email,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    email: str,

) -> Response[Union[ErrorBody, SSORoute]]:
    """ 按已验证邮箱域名查询租户 SSO 入口

     公开接口，按客户端 IP 限流。仅返回有效租户启用的 SSO。错误码：`NOT_FOUND`、`RATE_LIMITED`。

    Args:
        email (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SSORoute]]
     """


    kwargs = _get_kwargs(
        email=email,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    email: str,

) -> Optional[Union[ErrorBody, SSORoute]]:
    """ 按已验证邮箱域名查询租户 SSO 入口

     公开接口，按客户端 IP 限流。仅返回有效租户启用的 SSO。错误码：`NOT_FOUND`、`RATE_LIMITED`。

    Args:
        email (str):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SSORoute]
     """


    return (await asyncio_detailed(
        client=client,
email=email,

    )).parsed
