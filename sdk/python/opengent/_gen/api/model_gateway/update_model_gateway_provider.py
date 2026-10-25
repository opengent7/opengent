from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_provider import ModelGatewayProvider
from ...models.update_model_gateway_provider_request import (
    UpdateModelGatewayProviderRequest,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    body: UpdateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/model-gateway/providers/{provider}".format(provider=provider,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    if response.status_code == 200:
        response_200 = ModelGatewayProvider.from_dict(response.json())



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
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayProvider]]:
    """ 修改模型网关供应商配置或外部连接

     租户管理员。省略的字段不修改；`plugin_key` 与 `upstream_provider` 不能修改。`inference_api_key` / `management_api_key`
    轮换对应凭据
    （只能替换，不能读取）；把 `management_base_url` 设为空串（且不提供 `management_api_key`）即移除管理连接与其凭据（管理级别须同时设为
    `none`）。管理级别不是 `none` 时，修改级别、管理凭据、管理地址或 `external_scope_ref` 都会重新探测级别（同新建）。
    被路由组草稿或当前发布版本引用时不能修改 `upstream_base_url`、`inference_base_url`、`external_scope_ref`（不能用原 ID
    指向另一个后端），应新建连接。插件对本租户不可用（未启用或平台禁止）时拒绝修改（`MODEL_GATEWAY_PLUGIN_DISABLED` /
    `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`），连接保留，仍可删除。托管轮换推理 Key 进行中时不能修改 `inference_api_key`
    （`OPERATION_IN_PROGRESS`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWE
    D`、`CONFLICT`、
    `OPERATION_IN_PROGRESS`、`MODEL_GATEWAY_PLUGIN_DISABLED`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`、`UNAVAILA
    BLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelGatewayProviderRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProvider]]
     """


    kwargs = _get_kwargs(
        provider=provider,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    """ 修改模型网关供应商配置或外部连接

     租户管理员。省略的字段不修改；`plugin_key` 与 `upstream_provider` 不能修改。`inference_api_key` / `management_api_key`
    轮换对应凭据
    （只能替换，不能读取）；把 `management_base_url` 设为空串（且不提供 `management_api_key`）即移除管理连接与其凭据（管理级别须同时设为
    `none`）。管理级别不是 `none` 时，修改级别、管理凭据、管理地址或 `external_scope_ref` 都会重新探测级别（同新建）。
    被路由组草稿或当前发布版本引用时不能修改 `upstream_base_url`、`inference_base_url`、`external_scope_ref`（不能用原 ID
    指向另一个后端），应新建连接。插件对本租户不可用（未启用或平台禁止）时拒绝修改（`MODEL_GATEWAY_PLUGIN_DISABLED` /
    `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`），连接保留，仍可删除。托管轮换推理 Key 进行中时不能修改 `inference_api_key`
    （`OPERATION_IN_PROGRESS`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWE
    D`、`CONFLICT`、
    `OPERATION_IN_PROGRESS`、`MODEL_GATEWAY_PLUGIN_DISABLED`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`、`UNAVAILA
    BLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelGatewayProviderRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProvider]
     """


    return sync_detailed(
        provider=provider,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayProvider]]:
    """ 修改模型网关供应商配置或外部连接

     租户管理员。省略的字段不修改；`plugin_key` 与 `upstream_provider` 不能修改。`inference_api_key` / `management_api_key`
    轮换对应凭据
    （只能替换，不能读取）；把 `management_base_url` 设为空串（且不提供 `management_api_key`）即移除管理连接与其凭据（管理级别须同时设为
    `none`）。管理级别不是 `none` 时，修改级别、管理凭据、管理地址或 `external_scope_ref` 都会重新探测级别（同新建）。
    被路由组草稿或当前发布版本引用时不能修改 `upstream_base_url`、`inference_base_url`、`external_scope_ref`（不能用原 ID
    指向另一个后端），应新建连接。插件对本租户不可用（未启用或平台禁止）时拒绝修改（`MODEL_GATEWAY_PLUGIN_DISABLED` /
    `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`），连接保留，仍可删除。托管轮换推理 Key 进行中时不能修改 `inference_api_key`
    （`OPERATION_IN_PROGRESS`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWE
    D`、`CONFLICT`、
    `OPERATION_IN_PROGRESS`、`MODEL_GATEWAY_PLUGIN_DISABLED`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`、`UNAVAILA
    BLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelGatewayProviderRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProvider]]
     """


    kwargs = _get_kwargs(
        provider=provider,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelGatewayProviderRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayProvider]]:
    """ 修改模型网关供应商配置或外部连接

     租户管理员。省略的字段不修改；`plugin_key` 与 `upstream_provider` 不能修改。`inference_api_key` / `management_api_key`
    轮换对应凭据
    （只能替换，不能读取）；把 `management_base_url` 设为空串（且不提供 `management_api_key`）即移除管理连接与其凭据（管理级别须同时设为
    `none`）。管理级别不是 `none` 时，修改级别、管理凭据、管理地址或 `external_scope_ref` 都会重新探测级别（同新建）。
    被路由组草稿或当前发布版本引用时不能修改 `upstream_base_url`、`inference_base_url`、`external_scope_ref`（不能用原 ID
    指向另一个后端），应新建连接。插件对本租户不可用（未启用或平台禁止）时拒绝修改（`MODEL_GATEWAY_PLUGIN_DISABLED` /
    `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`），连接保留，仍可删除。托管轮换推理 Key 进行中时不能修改 `inference_api_key`
    （`OPERATION_IN_PROGRESS`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWE
    D`、`CONFLICT`、
    `OPERATION_IN_PROGRESS`、`MODEL_GATEWAY_PLUGIN_DISABLED`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`、`UNAVAILA
    BLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelGatewayProviderRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProvider]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
