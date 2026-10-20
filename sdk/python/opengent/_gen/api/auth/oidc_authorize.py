from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant_slug: str,
    *,
    return_to: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["return_to"] = return_to


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/auth/oidc/{tenant_slug}/authorize".format(tenant_slug=tenant_slug,),
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Any]:
    if response.status_code == 302:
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
    tenant_slug: str,
    *,
    client: Union[AuthenticatedClient, Client],
    return_to: Union[Unset, str] = UNSET,

) -> Response[Any]:
    """ 发起 SSO 登录

     公开接口，供浏览器直接访问。跳转到租户身份提供方（授权码 + PKCE S256）。
    企业微信：User-Agent 含 `wxwork`（在企业微信客户端内打开）时改用网页授权（`scope=snsapi_privateinfo`），否则为扫码登录。
    失败时跳转到 `{public_url}/login?sso_error=<原因>`（not_configured、idp_unavailable、rate_limited 等）。

    Args:
        tenant_slug (str):  Example: acme.
        return_to (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any]
     """


    kwargs = _get_kwargs(
        tenant_slug=tenant_slug,
return_to=return_to,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


async def asyncio_detailed(
    tenant_slug: str,
    *,
    client: Union[AuthenticatedClient, Client],
    return_to: Union[Unset, str] = UNSET,

) -> Response[Any]:
    """ 发起 SSO 登录

     公开接口，供浏览器直接访问。跳转到租户身份提供方（授权码 + PKCE S256）。
    企业微信：User-Agent 含 `wxwork`（在企业微信客户端内打开）时改用网页授权（`scope=snsapi_privateinfo`），否则为扫码登录。
    失败时跳转到 `{public_url}/login?sso_error=<原因>`（not_configured、idp_unavailable、rate_limited 等）。

    Args:
        tenant_slug (str):  Example: acme.
        return_to (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any]
     """


    kwargs = _get_kwargs(
        tenant_slug=tenant_slug,
return_to=return_to,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

