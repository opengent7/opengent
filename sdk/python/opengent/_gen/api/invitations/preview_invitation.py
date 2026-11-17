from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.invitation_preview import InvitationPreview
from ...models.invitation_token_request import InvitationTokenRequest
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: InvitationTokenRequest,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}


    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/invitations:preview",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InvitationPreview]]:
    if response.status_code == 200:
        response_200 = InvitationPreview.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 410:
        response_410 = ErrorBody.from_dict(response.json())



        return response_410

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InvitationPreview]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: InvitationTokenRequest,

) -> Response[Union[ErrorBody, InvitationPreview]]:
    """ 查看邀请

     公开接口，凭邀请令牌查看邀请所属租户与邮箱（令牌放在请求体中，不进入 URL 与访问日志）。错误码：`INVITATION_INVALID`。

    Args:
        body (InvitationTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InvitationPreview]]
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
    body: InvitationTokenRequest,

) -> Optional[Union[ErrorBody, InvitationPreview]]:
    """ 查看邀请

     公开接口，凭邀请令牌查看邀请所属租户与邮箱（令牌放在请求体中，不进入 URL 与访问日志）。错误码：`INVITATION_INVALID`。

    Args:
        body (InvitationTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InvitationPreview]
     """


    return sync_detailed(
        client=client,
body=body,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: InvitationTokenRequest,

) -> Response[Union[ErrorBody, InvitationPreview]]:
    """ 查看邀请

     公开接口，凭邀请令牌查看邀请所属租户与邮箱（令牌放在请求体中，不进入 URL 与访问日志）。错误码：`INVITATION_INVALID`。

    Args:
        body (InvitationTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InvitationPreview]]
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
    body: InvitationTokenRequest,

) -> Optional[Union[ErrorBody, InvitationPreview]]:
    """ 查看邀请

     公开接口，凭邀请令牌查看邀请所属租户与邮箱（令牌放在请求体中，不进入 URL 与访问日志）。错误码：`INVITATION_INVALID`。

    Args:
        body (InvitationTokenRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InvitationPreview]
     """


    return (await asyncio_detailed(
        client=client,
body=body,

    )).parsed
