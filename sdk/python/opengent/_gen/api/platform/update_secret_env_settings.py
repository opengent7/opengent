from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.secret_env_settings import SecretEnvSettings
from ...models.secret_env_settings_update import SecretEnvSettingsUpdate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: SecretEnvSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/platform/secret-env-settings",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SecretEnvSettings]]:
    if response.status_code == 200:
        response_200 = SecretEnvSettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SecretEnvSettings]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: SecretEnvSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SecretEnvSettings]]:
    """ 修改密钥环境变量设置

     超级管理员，整体替换放行的 `T3CODE_` 变量名（只能取 `candidates` 中的值，写审计）。放行后成员可以新建该变量名的 env 密钥并
    绑定到实例，实例重启后注入 T3 进程环境；撤销放行后已有的密钥不能再绑定，已绑定的在实例启动时跳过（`useInstanceSecrets` 审计的
    `skipped_secret_ids`）。Runtime Agent 仍会丢弃启用 ChatGPT Token Sharing（个人订阅）的 Codex 启动参数。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`details.field=bindable_t3code_env_names`）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SecretEnvSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SecretEnvSettings]]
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
    body: SecretEnvSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SecretEnvSettings]]:
    """ 修改密钥环境变量设置

     超级管理员，整体替换放行的 `T3CODE_` 变量名（只能取 `candidates` 中的值，写审计）。放行后成员可以新建该变量名的 env 密钥并
    绑定到实例，实例重启后注入 T3 进程环境；撤销放行后已有的密钥不能再绑定，已绑定的在实例启动时跳过（`useInstanceSecrets` 审计的
    `skipped_secret_ids`）。Runtime Agent 仍会丢弃启用 ChatGPT Token Sharing（个人订阅）的 Codex 启动参数。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`details.field=bindable_t3code_env_names`）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SecretEnvSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SecretEnvSettings]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: SecretEnvSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SecretEnvSettings]]:
    """ 修改密钥环境变量设置

     超级管理员，整体替换放行的 `T3CODE_` 变量名（只能取 `candidates` 中的值，写审计）。放行后成员可以新建该变量名的 env 密钥并
    绑定到实例，实例重启后注入 T3 进程环境；撤销放行后已有的密钥不能再绑定，已绑定的在实例启动时跳过（`useInstanceSecrets` 审计的
    `skipped_secret_ids`）。Runtime Agent 仍会丢弃启用 ChatGPT Token Sharing（个人订阅）的 Codex 启动参数。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`details.field=bindable_t3code_env_names`）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SecretEnvSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SecretEnvSettings]]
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
    body: SecretEnvSettingsUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SecretEnvSettings]]:
    """ 修改密钥环境变量设置

     超级管理员，整体替换放行的 `T3CODE_` 变量名（只能取 `candidates` 中的值，写审计）。放行后成员可以新建该变量名的 env 密钥并
    绑定到实例，实例重启后注入 T3 进程环境；撤销放行后已有的密钥不能再绑定，已绑定的在实例启动时跳过（`useInstanceSecrets` 审计的
    `skipped_secret_ids`）。Runtime Agent 仍会丢弃启用 ChatGPT Token Sharing（个人订阅）的 Codex 启动参数。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`details.field=bindable_t3code_env_names`）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SecretEnvSettingsUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SecretEnvSettings]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
