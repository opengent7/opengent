from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.refresh_request import RefreshRequest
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
        "url": "/auth/logout",
        "cookies": cookies,
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Any]:
    if response.status_code == 204:
        return None

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Any]:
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

) -> Response[Any]:
    """ 登出

     吊销 Refresh Token 所属的登录会话并清除 Cookie。令牌无效或缺失时同样返回 204（幂等）。

    Args:
        field_host_og_refresh (Union[Unset, str]):
        body (RefreshRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any]
     """


    kwargs = _get_kwargs(
        body=body,
field_host_og_refresh=field_host_og_refresh,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RefreshRequest,
    field_host_og_refresh: Union[Unset, str] = UNSET,

) -> Response[Any]:
    """ 登出

     吊销 Refresh Token 所属的登录会话并清除 Cookie。令牌无效或缺失时同样返回 204（幂等）。

    Args:
        field_host_og_refresh (Union[Unset, str]):
        body (RefreshRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any]
     """


    kwargs = _get_kwargs(
        body=body,
field_host_og_refresh=field_host_og_refresh,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

