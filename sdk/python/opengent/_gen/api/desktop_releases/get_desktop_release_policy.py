from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.desktop_channel_policy_list import DesktopChannelPolicyList
from ...types import UNSET, Response


def _get_kwargs(
    
) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/desktop-releases/policy",
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[DesktopChannelPolicyList]:
    if response.status_code == 200:
        response_200 = DesktopChannelPolicyList.from_dict(response.json())



        return response_200

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[DesktopChannelPolicyList]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[DesktopChannelPolicyList]:
    """ 桌面端更新策略（公开）

     返回 stable 和 beta 的策略；未设置版本时为空字符串。更新地址来自 http.public_url，未配置时为相对路径。错误码：无。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DesktopChannelPolicyList]
     """


    kwargs = _get_kwargs(
        
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[DesktopChannelPolicyList]:
    """ 桌面端更新策略（公开）

     返回 stable 和 beta 的策略；未设置版本时为空字符串。更新地址来自 http.public_url，未配置时为相对路径。错误码：无。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DesktopChannelPolicyList
     """


    return sync_detailed(
        client=client,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[DesktopChannelPolicyList]:
    """ 桌面端更新策略（公开）

     返回 stable 和 beta 的策略；未设置版本时为空字符串。更新地址来自 http.public_url，未配置时为相对路径。错误码：无。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[DesktopChannelPolicyList]
     """


    kwargs = _get_kwargs(
        
    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[DesktopChannelPolicyList]:
    """ 桌面端更新策略（公开）

     返回 stable 和 beta 的策略；未设置版本时为空字符串。更新地址来自 http.public_url，未配置时为相对路径。错误码：无。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        DesktopChannelPolicyList
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
