from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant_slug: str,
    *,
    code: Union[Unset, str] = UNSET,
    state: Union[Unset, str] = UNSET,
    auth_code: Union[Unset, str] = UNSET,
    error: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["code"] = code

    params["state"] = state

    params["authCode"] = auth_code

    params["error"] = error


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/auth/oidc/{tenant_slug}/callback".format(tenant_slug=tenant_slug,),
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
    code: Union[Unset, str] = UNSET,
    state: Union[Unset, str] = UNSET,
    auth_code: Union[Unset, str] = UNSET,
    error: Union[Unset, str] = UNSET,

) -> Response[Any]:
    """ SSO 回调

     公开接口，由身份提供方跳转。成功时下发 Refresh Token Cookie 并跳转到 `return_to`（客户端随后调用 `/auth/refresh`）；
    失败时跳转到 `{public_url}/login?sso_error=<原因>`（invalid_state、email_not_verified、email_missing、wecom_open
    _in_app（企业微信扫码登录取不到邮箱，需在企业微信中打开登录页授权）、org_mismatch、no_role、membership_disabled 等）。

    Args:
        tenant_slug (str):  Example: acme.
        code (Union[Unset, str]):
        state (Union[Unset, str]):
        auth_code (Union[Unset, str]):
        error (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any]
     """


    kwargs = _get_kwargs(
        tenant_slug=tenant_slug,
code=code,
state=state,
auth_code=auth_code,
error=error,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)


async def asyncio_detailed(
    tenant_slug: str,
    *,
    client: Union[AuthenticatedClient, Client],
    code: Union[Unset, str] = UNSET,
    state: Union[Unset, str] = UNSET,
    auth_code: Union[Unset, str] = UNSET,
    error: Union[Unset, str] = UNSET,

) -> Response[Any]:
    """ SSO 回调

     公开接口，由身份提供方跳转。成功时下发 Refresh Token Cookie 并跳转到 `return_to`（客户端随后调用 `/auth/refresh`）；
    失败时跳转到 `{public_url}/login?sso_error=<原因>`（invalid_state、email_not_verified、email_missing、wecom_open
    _in_app（企业微信扫码登录取不到邮箱，需在企业微信中打开登录页授权）、org_mismatch、no_role、membership_disabled 等）。

    Args:
        tenant_slug (str):  Example: acme.
        code (Union[Unset, str]):
        state (Union[Unset, str]):
        auth_code (Union[Unset, str]):
        error (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Any]
     """


    kwargs = _get_kwargs(
        tenant_slug=tenant_slug,
code=code,
state=state,
auth_code=auth_code,
error=error,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

