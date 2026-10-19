from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.desktop_channel import DesktopChannel
from ...models.desktop_release_list import DesktopReleaseList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    channel: Union[Unset, DesktopChannel] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    json_channel: Union[Unset, str] = UNSET
    if not isinstance(channel, Unset):
        json_channel = channel.value

    params["channel"] = json_channel

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/desktop-releases",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[DesktopReleaseList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = DesktopReleaseList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[DesktopReleaseList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    channel: Union[Unset, DesktopChannel] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[DesktopReleaseList, ErrorBody]]:
    """ 桌面端版本列表（超级管理员）

     按创建时间倒序，游标分页。错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        channel (Union[Unset, DesktopChannel]):  Example: stable.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DesktopReleaseList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        channel=channel,
page_size=page_size,
page_token=page_token,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    channel: Union[Unset, DesktopChannel] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[DesktopReleaseList, ErrorBody]]:
    """ 桌面端版本列表（超级管理员）

     按创建时间倒序，游标分页。错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        channel (Union[Unset, DesktopChannel]):  Example: stable.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DesktopReleaseList, ErrorBody]
     """


    return sync_detailed(
        client=client,
channel=channel,
page_size=page_size,
page_token=page_token,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    channel: Union[Unset, DesktopChannel] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[DesktopReleaseList, ErrorBody]]:
    """ 桌面端版本列表（超级管理员）

     按创建时间倒序，游标分页。错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        channel (Union[Unset, DesktopChannel]):  Example: stable.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DesktopReleaseList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        channel=channel,
page_size=page_size,
page_token=page_token,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    channel: Union[Unset, DesktopChannel] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[DesktopReleaseList, ErrorBody]]:
    """ 桌面端版本列表（超级管理员）

     按创建时间倒序，游标分页。错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        channel (Union[Unset, DesktopChannel]):  Example: stable.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DesktopReleaseList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
channel=channel,
page_size=page_size,
page_token=page_token,

    )).parsed
