from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_package_settings import AgentPackageSettings
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: AgentPackageSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/platform/agent-package-settings",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AgentPackageSettings, ErrorBody]]:
    if response.status_code == 200:
        response_200 = AgentPackageSettings.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[AgentPackageSettings, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: AgentPackageSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[AgentPackageSettings, ErrorBody]]:
    """ 修改 Agent 制品设置

     超级管理员，写审计。`cli_source` 与 `auto_fetch_on_publish` 整体替换；其余开关省略时保持当前值。变更在实例下次启动、唤醒或
    重启时生效（`gc_unreferenced_objects` 与 `fetch_verified_only` 立即生效）。部署没有配置对象存储时不能把 `cli_source` 改为
    `package`
    （`OBJECT_STORAGE_NOT_CONFIGURED`，`details.field=cli_source`）；已经是 `package` 时（对象存储是之后去掉的）仍可保存，响应的
    `effective` 为 false。请求体中的 `effective` 与 `ineffective_reason` 被忽略。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`start_wait`、`start_wait_seconds` 超出
    10–1800）、`OBJECT_STORAGE_NOT_CONFIGURED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (AgentPackageSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentPackageSettings, ErrorBody]]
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
    body: AgentPackageSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[AgentPackageSettings, ErrorBody]]:
    """ 修改 Agent 制品设置

     超级管理员，写审计。`cli_source` 与 `auto_fetch_on_publish` 整体替换；其余开关省略时保持当前值。变更在实例下次启动、唤醒或
    重启时生效（`gc_unreferenced_objects` 与 `fetch_verified_only` 立即生效）。部署没有配置对象存储时不能把 `cli_source` 改为
    `package`
    （`OBJECT_STORAGE_NOT_CONFIGURED`，`details.field=cli_source`）；已经是 `package` 时（对象存储是之后去掉的）仍可保存，响应的
    `effective` 为 false。请求体中的 `effective` 与 `ineffective_reason` 被忽略。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`start_wait`、`start_wait_seconds` 超出
    10–1800）、`OBJECT_STORAGE_NOT_CONFIGURED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (AgentPackageSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentPackageSettings, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: AgentPackageSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[AgentPackageSettings, ErrorBody]]:
    """ 修改 Agent 制品设置

     超级管理员，写审计。`cli_source` 与 `auto_fetch_on_publish` 整体替换；其余开关省略时保持当前值。变更在实例下次启动、唤醒或
    重启时生效（`gc_unreferenced_objects` 与 `fetch_verified_only` 立即生效）。部署没有配置对象存储时不能把 `cli_source` 改为
    `package`
    （`OBJECT_STORAGE_NOT_CONFIGURED`，`details.field=cli_source`）；已经是 `package` 时（对象存储是之后去掉的）仍可保存，响应的
    `effective` 为 false。请求体中的 `effective` 与 `ineffective_reason` 被忽略。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`start_wait`、`start_wait_seconds` 超出
    10–1800）、`OBJECT_STORAGE_NOT_CONFIGURED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (AgentPackageSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentPackageSettings, ErrorBody]]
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
    body: AgentPackageSettings,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[AgentPackageSettings, ErrorBody]]:
    """ 修改 Agent 制品设置

     超级管理员，写审计。`cli_source` 与 `auto_fetch_on_publish` 整体替换；其余开关省略时保持当前值。变更在实例下次启动、唤醒或
    重启时生效（`gc_unreferenced_objects` 与 `fetch_verified_only` 立即生效）。部署没有配置对象存储时不能把 `cli_source` 改为
    `package`
    （`OBJECT_STORAGE_NOT_CONFIGURED`，`details.field=cli_source`）；已经是 `package` 时（对象存储是之后去掉的）仍可保存，响应的
    `effective` 为 false。请求体中的 `effective` 与 `ineffective_reason` 被忽略。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`（`start_wait`、`start_wait_seconds` 超出
    10–1800）、`OBJECT_STORAGE_NOT_CONFIGURED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (AgentPackageSettings):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentPackageSettings, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
