from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_model_provider_request import CreateModelProviderRequest
from ...models.error_body import ErrorBody
from ...models.model_provider import ModelProvider
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-providers",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelProvider]]:
    if response.status_code == 201:
        response_201 = ModelProvider.from_dict(response.json())



        return response_201

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelProvider]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelProvider]]:
    """ 新建模型供应商

     租户管理员。`anthropic` 类型供 Claude Code 使用，`openai` 类型（Responses API）供 Codex 使用；每种类型最多一个。
    `allowed_project_ids` 为空表示对全部项目可用。API Key 保存为租户级 `api_key` 密钥（信封加密，只写不读），供应商引用它；
    也可以用 `secret_id` 引用已有的密钥。实例在启动时获得本项目可用的供应商配置，修改后需重启实例生效。
    `credential_mode` 默认 `substitute`：实例内只有占位凭据，真实 Key 只在 Gateway 的凭据代换端点中使用（D-057）；
    `direct` 要求租户安全策略允许直接注入。
    `base_url` 不能指向云元数据、链路本地、未指定或组播地址（含十进制 / 八进制等数字写法、IPv4 映射的 IPv6 与元数据主机名），
    否则为 `ADDRESS_NOT_ALLOWED`（`details.field=base_url`）；回环与内网地址允许（私有化部署）。域名解析到这些地址时代换路径
    `/p/` 在连接前拒绝（403）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`INVALID_STATE`（策略不允许直接注入）、`CONFLIC
    T`（该类型已存在）、`UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelProviderRequest): `api_key` 与 `secret_id` 二选一：提供 `api_key` 时自动创建租户级
            `api_key` 密钥并引用它

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelProvider]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelProvider]]:
    """ 新建模型供应商

     租户管理员。`anthropic` 类型供 Claude Code 使用，`openai` 类型（Responses API）供 Codex 使用；每种类型最多一个。
    `allowed_project_ids` 为空表示对全部项目可用。API Key 保存为租户级 `api_key` 密钥（信封加密，只写不读），供应商引用它；
    也可以用 `secret_id` 引用已有的密钥。实例在启动时获得本项目可用的供应商配置，修改后需重启实例生效。
    `credential_mode` 默认 `substitute`：实例内只有占位凭据，真实 Key 只在 Gateway 的凭据代换端点中使用（D-057）；
    `direct` 要求租户安全策略允许直接注入。
    `base_url` 不能指向云元数据、链路本地、未指定或组播地址（含十进制 / 八进制等数字写法、IPv4 映射的 IPv6 与元数据主机名），
    否则为 `ADDRESS_NOT_ALLOWED`（`details.field=base_url`）；回环与内网地址允许（私有化部署）。域名解析到这些地址时代换路径
    `/p/` 在连接前拒绝（403）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`INVALID_STATE`（策略不允许直接注入）、`CONFLIC
    T`（该类型已存在）、`UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelProviderRequest): `api_key` 与 `secret_id` 二选一：提供 `api_key` 时自动创建租户级
            `api_key` 密钥并引用它

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelProvider]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelProvider]]:
    """ 新建模型供应商

     租户管理员。`anthropic` 类型供 Claude Code 使用，`openai` 类型（Responses API）供 Codex 使用；每种类型最多一个。
    `allowed_project_ids` 为空表示对全部项目可用。API Key 保存为租户级 `api_key` 密钥（信封加密，只写不读），供应商引用它；
    也可以用 `secret_id` 引用已有的密钥。实例在启动时获得本项目可用的供应商配置，修改后需重启实例生效。
    `credential_mode` 默认 `substitute`：实例内只有占位凭据，真实 Key 只在 Gateway 的凭据代换端点中使用（D-057）；
    `direct` 要求租户安全策略允许直接注入。
    `base_url` 不能指向云元数据、链路本地、未指定或组播地址（含十进制 / 八进制等数字写法、IPv4 映射的 IPv6 与元数据主机名），
    否则为 `ADDRESS_NOT_ALLOWED`（`details.field=base_url`）；回环与内网地址允许（私有化部署）。域名解析到这些地址时代换路径
    `/p/` 在连接前拒绝（403）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`INVALID_STATE`（策略不允许直接注入）、`CONFLIC
    T`（该类型已存在）、`UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelProviderRequest): `api_key` 与 `secret_id` 二选一：提供 `api_key` 时自动创建租户级
            `api_key` 密钥并引用它

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelProvider]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelProvider]]:
    """ 新建模型供应商

     租户管理员。`anthropic` 类型供 Claude Code 使用，`openai` 类型（Responses API）供 Codex 使用；每种类型最多一个。
    `allowed_project_ids` 为空表示对全部项目可用。API Key 保存为租户级 `api_key` 密钥（信封加密，只写不读），供应商引用它；
    也可以用 `secret_id` 引用已有的密钥。实例在启动时获得本项目可用的供应商配置，修改后需重启实例生效。
    `credential_mode` 默认 `substitute`：实例内只有占位凭据，真实 Key 只在 Gateway 的凭据代换端点中使用（D-057）；
    `direct` 要求租户安全策略允许直接注入。
    `base_url` 不能指向云元数据、链路本地、未指定或组播地址（含十进制 / 八进制等数字写法、IPv4 映射的 IPv6 与元数据主机名），
    否则为 `ADDRESS_NOT_ALLOWED`（`details.field=base_url`）；回环与内网地址允许（私有化部署）。域名解析到这些地址时代换路径
    `/p/` 在连接前拒绝（403）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`INVALID_STATE`（策略不允许直接注入）、`CONFLIC
    T`（该类型已存在）、`UNAVAILABLE`（未配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelProviderRequest): `api_key` 与 `secret_id` 二选一：提供 `api_key` 时自动创建租户级
            `api_key` 密钥并引用它

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelProvider]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
