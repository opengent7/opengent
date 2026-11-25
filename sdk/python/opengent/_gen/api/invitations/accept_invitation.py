from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.accept_invitation_request import AcceptInvitationRequest
from ...models.accept_invitation_response import AcceptInvitationResponse
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: AcceptInvitationRequest,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}


    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/invitations:accept",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AcceptInvitationResponse, ErrorBody]]:
    if response.status_code == 201:
        response_201 = AcceptInvitationResponse.from_dict(response.json())



        return response_201

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 410:
        response_410 = ErrorBody.from_dict(response.json())



        return response_410

    if response.status_code == 429:
        response_429 = ErrorBody.from_dict(response.json())



        return response_429

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[AcceptInvitationResponse, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: AcceptInvitationRequest,

) -> Response[Union[AcceptInvitationResponse, ErrorBody]]:
    """ 接受邀请

     公开接口。为邀请邮箱创建本地账号并加入租户与指定项目；该邮箱在邀请后已注册时直接加入，不修改其密码。
    成功后用邮箱与密码登录。错误码：`INVITATION_INVALID`（不存在、已过期、已使用或已吊销）、`WEAK_PASSWORD`、`INVALID_ARGUMENT`、
    `RATE_LIMITED`（按来源 IP 限流，`details.retry_after_seconds` 为建议等待秒数）。

    Args:
        body (AcceptInvitationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AcceptInvitationResponse, ErrorBody]]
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
    body: AcceptInvitationRequest,

) -> Optional[Union[AcceptInvitationResponse, ErrorBody]]:
    """ 接受邀请

     公开接口。为邀请邮箱创建本地账号并加入租户与指定项目；该邮箱在邀请后已注册时直接加入，不修改其密码。
    成功后用邮箱与密码登录。错误码：`INVITATION_INVALID`（不存在、已过期、已使用或已吊销）、`WEAK_PASSWORD`、`INVALID_ARGUMENT`、
    `RATE_LIMITED`（按来源 IP 限流，`details.retry_after_seconds` 为建议等待秒数）。

    Args:
        body (AcceptInvitationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AcceptInvitationResponse, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: AcceptInvitationRequest,

) -> Response[Union[AcceptInvitationResponse, ErrorBody]]:
    """ 接受邀请

     公开接口。为邀请邮箱创建本地账号并加入租户与指定项目；该邮箱在邀请后已注册时直接加入，不修改其密码。
    成功后用邮箱与密码登录。错误码：`INVITATION_INVALID`（不存在、已过期、已使用或已吊销）、`WEAK_PASSWORD`、`INVALID_ARGUMENT`、
    `RATE_LIMITED`（按来源 IP 限流，`details.retry_after_seconds` 为建议等待秒数）。

    Args:
        body (AcceptInvitationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AcceptInvitationResponse, ErrorBody]]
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
    body: AcceptInvitationRequest,

) -> Optional[Union[AcceptInvitationResponse, ErrorBody]]:
    """ 接受邀请

     公开接口。为邀请邮箱创建本地账号并加入租户与指定项目；该邮箱在邀请后已注册时直接加入，不修改其密码。
    成功后用邮箱与密码登录。错误码：`INVITATION_INVALID`（不存在、已过期、已使用或已吊销）、`WEAK_PASSWORD`、`INVALID_ARGUMENT`、
    `RATE_LIMITED`（按来源 IP 限流，`details.retry_after_seconds` 为建议等待秒数）。

    Args:
        body (AcceptInvitationRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AcceptInvitationResponse, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,

    )).parsed
