from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.relay_settings import RelaySettings
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: RelaySettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/platform/relay-settings",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, RelaySettings]]:
    if response.status_code == 200:
        response_200 = RelaySettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, RelaySettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RelaySettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RelaySettings]]:
    """ 修改公网中继设置

     超级管理员，整体替换并写审计 `updateRelaySettings`。修改 `platform_entry_chooser` 不影响已选择中继的目标与已有实例，只约束之后的
    修改；改为 `auto` 时已批准或待确认的申请在下一次续期时一并结束。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RelaySettings): 公网中继的平台开关（确认事项 34/53、49）。读取时未保存或无法识别的取值按默认值。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RelaySettings]]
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
    body: RelaySettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RelaySettings]]:
    """ 修改公网中继设置

     超级管理员，整体替换并写审计 `updateRelaySettings`。修改 `platform_entry_chooser` 不影响已选择中继的目标与已有实例，只约束之后的
    修改；改为 `auto` 时已批准或待确认的申请在下一次续期时一并结束。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RelaySettings): 公网中继的平台开关（确认事项 34/53、49）。读取时未保存或无法识别的取值按默认值。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RelaySettings]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: RelaySettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, RelaySettings]]:
    """ 修改公网中继设置

     超级管理员，整体替换并写审计 `updateRelaySettings`。修改 `platform_entry_chooser` 不影响已选择中继的目标与已有实例，只约束之后的
    修改；改为 `auto` 时已批准或待确认的申请在下一次续期时一并结束。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RelaySettings): 公网中继的平台开关（确认事项 34/53、49）。读取时未保存或无法识别的取值按默认值。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, RelaySettings]]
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
    body: RelaySettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, RelaySettings]]:
    """ 修改公网中继设置

     超级管理员，整体替换并写审计 `updateRelaySettings`。修改 `platform_entry_chooser` 不影响已选择中继的目标与已有实例，只约束之后的
    修改；改为 `auto` 时已批准或待确认的申请在下一次续期时一并结束。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RelaySettings): 公网中继的平台开关（确认事项 34/53、49）。读取时未保存或无法识别的取值按默认值。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, RelaySettings]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
