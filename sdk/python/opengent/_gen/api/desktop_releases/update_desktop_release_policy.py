from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.desktop_channel import DesktopChannel
from ...models.desktop_channel_policy import DesktopChannelPolicy
from ...models.desktop_channel_policy_update import DesktopChannelPolicyUpdate
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    channel: DesktopChannel,
    *,
    body: DesktopChannelPolicyUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/desktop-releases/policy/{channel}".format(channel=channel,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[DesktopChannelPolicy, ErrorBody]]:
    if response.status_code == 200:
        response_200 = DesktopChannelPolicy.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[DesktopChannelPolicy, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    channel: DesktopChannel,
    *,
    client: Union[AuthenticatedClient, Client],
    body: DesktopChannelPolicyUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[DesktopChannelPolicy, ErrorBody]]:
    """ 设置桌面端通道策略（超级管理员）

     整体替换；版本为严格 SemVer
    或空字符串（清除）。两者均设置时最低版本不得高于推荐版本。错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        channel (DesktopChannel):  Example: stable.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (DesktopChannelPolicyUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DesktopChannelPolicy, ErrorBody]]
     """


    kwargs = _get_kwargs(
        channel=channel,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    channel: DesktopChannel,
    *,
    client: Union[AuthenticatedClient, Client],
    body: DesktopChannelPolicyUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[DesktopChannelPolicy, ErrorBody]]:
    """ 设置桌面端通道策略（超级管理员）

     整体替换；版本为严格 SemVer
    或空字符串（清除）。两者均设置时最低版本不得高于推荐版本。错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        channel (DesktopChannel):  Example: stable.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (DesktopChannelPolicyUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DesktopChannelPolicy, ErrorBody]
     """


    return sync_detailed(
        channel=channel,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    channel: DesktopChannel,
    *,
    client: Union[AuthenticatedClient, Client],
    body: DesktopChannelPolicyUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[DesktopChannelPolicy, ErrorBody]]:
    """ 设置桌面端通道策略（超级管理员）

     整体替换；版本为严格 SemVer
    或空字符串（清除）。两者均设置时最低版本不得高于推荐版本。错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        channel (DesktopChannel):  Example: stable.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (DesktopChannelPolicyUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DesktopChannelPolicy, ErrorBody]]
     """


    kwargs = _get_kwargs(
        channel=channel,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    channel: DesktopChannel,
    *,
    client: Union[AuthenticatedClient, Client],
    body: DesktopChannelPolicyUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[DesktopChannelPolicy, ErrorBody]]:
    """ 设置桌面端通道策略（超级管理员）

     整体替换；版本为严格 SemVer
    或空字符串（清除）。两者均设置时最低版本不得高于推荐版本。错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        channel (DesktopChannel):  Example: stable.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (DesktopChannelPolicyUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DesktopChannelPolicy, ErrorBody]
     """


    return (await asyncio_detailed(
        channel=channel,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
