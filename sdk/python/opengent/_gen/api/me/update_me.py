from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.me import Me
from ...models.update_me_request import UpdateMeRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: UpdateMeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/me",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Me]]:
    if response.status_code == 200:
        response_200 = Me.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Me]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Me]]:
    r""" 修改个人资料与偏好

     修改姓名、语言、时区与界面偏好（需求文档 §10.4）。未提供的字段保持不变；`locale` / `timezone` 为空字符串表示清除
    （跟随租户默认）；`preferences` 中未提供的项保持不变。修改偏好后 `preferences_updated_at` 更新为服务器时间，
    桌面端据此与本机偏好按\"最后一次修改\"同步。错误码：`INVALID_ARGUMENT`、`UNAUTHENTICATED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateMeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Me]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Me]]:
    r""" 修改个人资料与偏好

     修改姓名、语言、时区与界面偏好（需求文档 §10.4）。未提供的字段保持不变；`locale` / `timezone` 为空字符串表示清除
    （跟随租户默认）；`preferences` 中未提供的项保持不变。修改偏好后 `preferences_updated_at` 更新为服务器时间，
    桌面端据此与本机偏好按\"最后一次修改\"同步。错误码：`INVALID_ARGUMENT`、`UNAUTHENTICATED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateMeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Me]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Me]]:
    r""" 修改个人资料与偏好

     修改姓名、语言、时区与界面偏好（需求文档 §10.4）。未提供的字段保持不变；`locale` / `timezone` 为空字符串表示清除
    （跟随租户默认）；`preferences` 中未提供的项保持不变。修改偏好后 `preferences_updated_at` 更新为服务器时间，
    桌面端据此与本机偏好按\"最后一次修改\"同步。错误码：`INVALID_ARGUMENT`、`UNAUTHENTICATED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateMeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Me]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMeRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Me]]:
    r""" 修改个人资料与偏好

     修改姓名、语言、时区与界面偏好（需求文档 §10.4）。未提供的字段保持不变；`locale` / `timezone` 为空字符串表示清除
    （跟随租户默认）；`preferences` 中未提供的项保持不变。修改偏好后 `preferences_updated_at` 更新为服务器时间，
    桌面端据此与本机偏好按\"最后一次修改\"同步。错误码：`INVALID_ARGUMENT`、`UNAUTHENTICATED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateMeRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Me]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
