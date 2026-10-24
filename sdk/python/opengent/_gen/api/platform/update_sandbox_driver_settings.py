from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.sandbox_driver_settings import SandboxDriverSettings
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: SandboxDriverSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/platform/sandbox-driver-settings",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SandboxDriverSettings]]:
    if response.status_code == 200:
        response_200 = SandboxDriverSettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SandboxDriverSettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: SandboxDriverSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SandboxDriverSettings]]:
    """ 修改平台提供的沙箱驱动

     超级管理员，整体替换并写审计 `updateSandboxDriverSettings`（修改前后的隐藏列表）。`hidden_drivers` 只能是已知的驱动名且不重复
    （否则 `INVALID_ARGUMENT`，`details.field=hidden_drivers`）。只约束之后新建的目标。错误码：`PERMISSION_DENIED`、`INVALID_A
    RGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SandboxDriverSettings): 平台提供哪些沙箱驱动（第 119、126 项）。记录隐藏的驱动：将来新注册的驱动默认提供。读取时忽略未知的驱动名。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SandboxDriverSettings]]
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
    body: SandboxDriverSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SandboxDriverSettings]]:
    """ 修改平台提供的沙箱驱动

     超级管理员，整体替换并写审计 `updateSandboxDriverSettings`（修改前后的隐藏列表）。`hidden_drivers` 只能是已知的驱动名且不重复
    （否则 `INVALID_ARGUMENT`，`details.field=hidden_drivers`）。只约束之后新建的目标。错误码：`PERMISSION_DENIED`、`INVALID_A
    RGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SandboxDriverSettings): 平台提供哪些沙箱驱动（第 119、126 项）。记录隐藏的驱动：将来新注册的驱动默认提供。读取时忽略未知的驱动名。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SandboxDriverSettings]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: SandboxDriverSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SandboxDriverSettings]]:
    """ 修改平台提供的沙箱驱动

     超级管理员，整体替换并写审计 `updateSandboxDriverSettings`（修改前后的隐藏列表）。`hidden_drivers` 只能是已知的驱动名且不重复
    （否则 `INVALID_ARGUMENT`，`details.field=hidden_drivers`）。只约束之后新建的目标。错误码：`PERMISSION_DENIED`、`INVALID_A
    RGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SandboxDriverSettings): 平台提供哪些沙箱驱动（第 119、126 项）。记录隐藏的驱动：将来新注册的驱动默认提供。读取时忽略未知的驱动名。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SandboxDriverSettings]]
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
    body: SandboxDriverSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SandboxDriverSettings]]:
    """ 修改平台提供的沙箱驱动

     超级管理员，整体替换并写审计 `updateSandboxDriverSettings`（修改前后的隐藏列表）。`hidden_drivers` 只能是已知的驱动名且不重复
    （否则 `INVALID_ARGUMENT`，`details.field=hidden_drivers`）。只约束之后新建的目标。错误码：`PERMISSION_DENIED`、`INVALID_A
    RGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SandboxDriverSettings): 平台提供哪些沙箱驱动（第 119、126 项）。记录隐藏的驱动：将来新注册的驱动默认提供。读取时忽略未知的驱动名。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SandboxDriverSettings]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
