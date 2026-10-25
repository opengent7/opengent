from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_model_gateway_provider_request import (
    CreateModelGatewayProviderRequest,
)
from ...models.error_body import ErrorBody
from ...models.model_gateway_provider import ModelGatewayProvider
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/providers",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    if response.status_code == 201:
        response_201 = ModelGatewayProvider.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayProvider]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayProvider]]:
    """ 新建模型网关供应商配置或外部连接

     租户管理员。`plugin_key` 决定种类且创建后不能修改：`opengent` 为自有供应商配置（`native`），需要 `upstream_provider`，
    可选 `upstream_base_url`（`openai_compatible` 必填），上游凭据在账户中维护；`cliproxyapi`、`new-api`、`sub2api` 为外部连接
    （`external_connector`），需要 `inference_base_url` 与 `inference_api_key`，管理连接 `management_base_url` 与
    `management_api_key` 同时提供或同时省略，推理与管理凭据分开保存。凭据只写不读（信封加密），不能被密钥接口、实例绑定或模型供应商选中。
    `management_scope: self` 时保存后同步经 Gateway 探测管理凭据所属的后端用户（最多约 10 秒，结果在 `management_result`，探测失败不影响
    保存）。地址不能指向回环（`INVALID_ARGUMENT`）或云元数据、链路本地等地址（`ADDRESS_NOT_ALLOWED`）。插件必须对本租户可用（`GET /model-
    gateway/plugins`）：本租户未启用时
    `MODEL_GATEWAY_PLUGIN_DISABLED`，平台禁止时
    `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、
    `CONFLICT`（名称已存在）、`MODEL_GATEWAY_PLUGIN_DISABLED`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`、`UNAVAILABLE`（未
    配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelGatewayProviderRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProvider]]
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
    body: CreateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    """ 新建模型网关供应商配置或外部连接

     租户管理员。`plugin_key` 决定种类且创建后不能修改：`opengent` 为自有供应商配置（`native`），需要 `upstream_provider`，
    可选 `upstream_base_url`（`openai_compatible` 必填），上游凭据在账户中维护；`cliproxyapi`、`new-api`、`sub2api` 为外部连接
    （`external_connector`），需要 `inference_base_url` 与 `inference_api_key`，管理连接 `management_base_url` 与
    `management_api_key` 同时提供或同时省略，推理与管理凭据分开保存。凭据只写不读（信封加密），不能被密钥接口、实例绑定或模型供应商选中。
    `management_scope: self` 时保存后同步经 Gateway 探测管理凭据所属的后端用户（最多约 10 秒，结果在 `management_result`，探测失败不影响
    保存）。地址不能指向回环（`INVALID_ARGUMENT`）或云元数据、链路本地等地址（`ADDRESS_NOT_ALLOWED`）。插件必须对本租户可用（`GET /model-
    gateway/plugins`）：本租户未启用时
    `MODEL_GATEWAY_PLUGIN_DISABLED`，平台禁止时
    `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、
    `CONFLICT`（名称已存在）、`MODEL_GATEWAY_PLUGIN_DISABLED`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`、`UNAVAILABLE`（未
    配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelGatewayProviderRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProvider]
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
    body: CreateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayProvider]]:
    """ 新建模型网关供应商配置或外部连接

     租户管理员。`plugin_key` 决定种类且创建后不能修改：`opengent` 为自有供应商配置（`native`），需要 `upstream_provider`，
    可选 `upstream_base_url`（`openai_compatible` 必填），上游凭据在账户中维护；`cliproxyapi`、`new-api`、`sub2api` 为外部连接
    （`external_connector`），需要 `inference_base_url` 与 `inference_api_key`，管理连接 `management_base_url` 与
    `management_api_key` 同时提供或同时省略，推理与管理凭据分开保存。凭据只写不读（信封加密），不能被密钥接口、实例绑定或模型供应商选中。
    `management_scope: self` 时保存后同步经 Gateway 探测管理凭据所属的后端用户（最多约 10 秒，结果在 `management_result`，探测失败不影响
    保存）。地址不能指向回环（`INVALID_ARGUMENT`）或云元数据、链路本地等地址（`ADDRESS_NOT_ALLOWED`）。插件必须对本租户可用（`GET /model-
    gateway/plugins`）：本租户未启用时
    `MODEL_GATEWAY_PLUGIN_DISABLED`，平台禁止时
    `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、
    `CONFLICT`（名称已存在）、`MODEL_GATEWAY_PLUGIN_DISABLED`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`、`UNAVAILABLE`（未
    配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelGatewayProviderRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProvider]]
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
    body: CreateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    """ 新建模型网关供应商配置或外部连接

     租户管理员。`plugin_key` 决定种类且创建后不能修改：`opengent` 为自有供应商配置（`native`），需要 `upstream_provider`，
    可选 `upstream_base_url`（`openai_compatible` 必填），上游凭据在账户中维护；`cliproxyapi`、`new-api`、`sub2api` 为外部连接
    （`external_connector`），需要 `inference_base_url` 与 `inference_api_key`，管理连接 `management_base_url` 与
    `management_api_key` 同时提供或同时省略，推理与管理凭据分开保存。凭据只写不读（信封加密），不能被密钥接口、实例绑定或模型供应商选中。
    `management_scope: self` 时保存后同步经 Gateway 探测管理凭据所属的后端用户（最多约 10 秒，结果在 `management_result`，探测失败不影响
    保存）。地址不能指向回环（`INVALID_ARGUMENT`）或云元数据、链路本地等地址（`ADDRESS_NOT_ALLOWED`）。插件必须对本租户可用（`GET /model-
    gateway/plugins`）：本租户未启用时
    `MODEL_GATEWAY_PLUGIN_DISABLED`，平台禁止时
    `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、
    `CONFLICT`（名称已存在）、`MODEL_GATEWAY_PLUGIN_DISABLED`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`、`UNAVAILABLE`（未
    配置密钥主密钥）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelGatewayProviderRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProvider]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
