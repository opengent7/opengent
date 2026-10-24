from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.sandbox_instance_settings import SandboxInstanceSettings
from ...models.sandbox_instance_settings_update import SandboxInstanceSettingsUpdate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: SandboxInstanceSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/platform/sandbox-instance-settings",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SandboxInstanceSettings]]:
    if response.status_code == 200:
        response_200 = SandboxInstanceSettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SandboxInstanceSettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: SandboxInstanceSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SandboxInstanceSettings]]:
    """ 修改沙箱实例设置

     超级管理员。省略的字段保持当前值；写审计 `updateSandboxInstanceSettings`（修改前后的取值）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`details.field=session_restart_warning_minutes`）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SandboxInstanceSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SandboxInstanceSettings]]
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
    body: SandboxInstanceSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SandboxInstanceSettings]]:
    """ 修改沙箱实例设置

     超级管理员。省略的字段保持当前值；写审计 `updateSandboxInstanceSettings`（修改前后的取值）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`details.field=session_restart_warning_minutes`）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SandboxInstanceSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SandboxInstanceSettings]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: SandboxInstanceSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SandboxInstanceSettings]]:
    """ 修改沙箱实例设置

     超级管理员。省略的字段保持当前值；写审计 `updateSandboxInstanceSettings`（修改前后的取值）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`details.field=session_restart_warning_minutes`）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SandboxInstanceSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SandboxInstanceSettings]]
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
    body: SandboxInstanceSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SandboxInstanceSettings]]:
    """ 修改沙箱实例设置

     超级管理员。省略的字段保持当前值；写审计 `updateSandboxInstanceSettings`（修改前后的取值）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`details.field=session_restart_warning_minutes`）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SandboxInstanceSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SandboxInstanceSettings]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
