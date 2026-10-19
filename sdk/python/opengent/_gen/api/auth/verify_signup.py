from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.signup_result import SignupResult
from ...models.verify_signup_body import VerifySignupBody
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: VerifySignupBody,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}


    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/auth/signup:verify",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SignupResult]]:
    if response.status_code == 200:
        response_200 = SignupResult.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SignupResult]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: VerifySignupBody,

) -> Response[Union[ErrorBody, SignupResult]]:
    """ 验证注册邮箱

     公开接口。兑换验证邮件中的令牌（24 小时有效，只能使用一次）。`open` 模式下立即创建租户、首个租户管理员与默认项目并登录
    （返回令牌，Refresh Token 以响应体下发）；`approval` 模式下转为待审批，超级管理员收到站内通知。
    错误码：`PERMISSION_DENIED`（未开放）、`INVALID_ARGUMENT`（令牌无效或已过期）、`CONFLICT`（slug 或邮箱已被占用）。

    Args:
        body (VerifySignupBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SignupResult]]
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
    body: VerifySignupBody,

) -> Optional[Union[ErrorBody, SignupResult]]:
    """ 验证注册邮箱

     公开接口。兑换验证邮件中的令牌（24 小时有效，只能使用一次）。`open` 模式下立即创建租户、首个租户管理员与默认项目并登录
    （返回令牌，Refresh Token 以响应体下发）；`approval` 模式下转为待审批，超级管理员收到站内通知。
    错误码：`PERMISSION_DENIED`（未开放）、`INVALID_ARGUMENT`（令牌无效或已过期）、`CONFLICT`（slug 或邮箱已被占用）。

    Args:
        body (VerifySignupBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SignupResult]
     """


    return sync_detailed(
        client=client,
body=body,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: VerifySignupBody,

) -> Response[Union[ErrorBody, SignupResult]]:
    """ 验证注册邮箱

     公开接口。兑换验证邮件中的令牌（24 小时有效，只能使用一次）。`open` 模式下立即创建租户、首个租户管理员与默认项目并登录
    （返回令牌，Refresh Token 以响应体下发）；`approval` 模式下转为待审批，超级管理员收到站内通知。
    错误码：`PERMISSION_DENIED`（未开放）、`INVALID_ARGUMENT`（令牌无效或已过期）、`CONFLICT`（slug 或邮箱已被占用）。

    Args:
        body (VerifySignupBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SignupResult]]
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
    body: VerifySignupBody,

) -> Optional[Union[ErrorBody, SignupResult]]:
    """ 验证注册邮箱

     公开接口。兑换验证邮件中的令牌（24 小时有效，只能使用一次）。`open` 模式下立即创建租户、首个租户管理员与默认项目并登录
    （返回令牌，Refresh Token 以响应体下发）；`approval` 模式下转为待审批，超级管理员收到站内通知。
    错误码：`PERMISSION_DENIED`（未开放）、`INVALID_ARGUMENT`（令牌无效或已过期）、`CONFLICT`（slug 或邮箱已被占用）。

    Args:
        body (VerifySignupBody):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SignupResult]
     """


    return (await asyncio_detailed(
        client=client,
body=body,

    )).parsed
