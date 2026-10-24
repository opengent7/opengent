from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_platform_plugin import ModelGatewayPlatformPlugin
from ...models.model_gateway_plugin_dedicated_management_request import (
    ModelGatewayPluginDedicatedManagementRequest,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    plugin: str,
    *,
    body: ModelGatewayPluginDedicatedManagementRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/platform/model-gateway/plugins/{plugin}:set-dedicated-management".format(plugin=plugin,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    if response.status_code == 200:
        response_200 = ModelGatewayPlatformPlugin.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: ModelGatewayPluginDedicatedManagementRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    """ 允许或禁止插件的专属后端级别管理

     超级管理员，同步 200（plan-model-gateway-plugins.md §6.1.1，产品决定 158）。外部连接的 `dedicated` 级别使用后端的全局管理凭据，
    只有平台为该插件打开本开关（默认关）、租户管理员确认后端只服务本租户且跨租户唯一性检查无冲突时才能使用。关闭后已保存为 `dedicated`
    的连接保留设置，但从下一个请求起不再具备该级别（读取返回 `isolation_required`，Gateway 不解密全局凭据），也不能新申请。只对提供
    dedicated 级别的插件（三个外部 connector）有效，自有内核为 `INVALID_ARGUMENT`。幂等，写跨租户审计
    `setModelGatewayPluginDedicatedManagement`（参数带 `previous`、`changed` 与申请了 dedicated 的连接数）。错误码：
    `PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ModelGatewayPluginDedicatedManagementRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: ModelGatewayPluginDedicatedManagementRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    """ 允许或禁止插件的专属后端级别管理

     超级管理员，同步 200（plan-model-gateway-plugins.md §6.1.1，产品决定 158）。外部连接的 `dedicated` 级别使用后端的全局管理凭据，
    只有平台为该插件打开本开关（默认关）、租户管理员确认后端只服务本租户且跨租户唯一性检查无冲突时才能使用。关闭后已保存为 `dedicated`
    的连接保留设置，但从下一个请求起不再具备该级别（读取返回 `isolation_required`，Gateway 不解密全局凭据），也不能新申请。只对提供
    dedicated 级别的插件（三个外部 connector）有效，自有内核为 `INVALID_ARGUMENT`。幂等，写跨租户审计
    `setModelGatewayPluginDedicatedManagement`（参数带 `previous`、`changed` 与申请了 dedicated 的连接数）。错误码：
    `PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ModelGatewayPluginDedicatedManagementRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPlatformPlugin]
     """


    return sync_detailed(
        plugin=plugin,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: ModelGatewayPluginDedicatedManagementRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    """ 允许或禁止插件的专属后端级别管理

     超级管理员，同步 200（plan-model-gateway-plugins.md §6.1.1，产品决定 158）。外部连接的 `dedicated` 级别使用后端的全局管理凭据，
    只有平台为该插件打开本开关（默认关）、租户管理员确认后端只服务本租户且跨租户唯一性检查无冲突时才能使用。关闭后已保存为 `dedicated`
    的连接保留设置，但从下一个请求起不再具备该级别（读取返回 `isolation_required`，Gateway 不解密全局凭据），也不能新申请。只对提供
    dedicated 级别的插件（三个外部 connector）有效，自有内核为 `INVALID_ARGUMENT`。幂等，写跨租户审计
    `setModelGatewayPluginDedicatedManagement`（参数带 `previous`、`changed` 与申请了 dedicated 的连接数）。错误码：
    `PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ModelGatewayPluginDedicatedManagementRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: ModelGatewayPluginDedicatedManagementRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    """ 允许或禁止插件的专属后端级别管理

     超级管理员，同步 200（plan-model-gateway-plugins.md §6.1.1，产品决定 158）。外部连接的 `dedicated` 级别使用后端的全局管理凭据，
    只有平台为该插件打开本开关（默认关）、租户管理员确认后端只服务本租户且跨租户唯一性检查无冲突时才能使用。关闭后已保存为 `dedicated`
    的连接保留设置，但从下一个请求起不再具备该级别（读取返回 `isolation_required`，Gateway 不解密全局凭据），也不能新申请。只对提供
    dedicated 级别的插件（三个外部 connector）有效，自有内核为 `INVALID_ARGUMENT`。幂等，写跨租户审计
    `setModelGatewayPluginDedicatedManagement`（参数带 `previous`、`changed` 与申请了 dedicated 的连接数）。错误码：
    `PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ModelGatewayPluginDedicatedManagementRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPlatformPlugin]
     """


    return (await asyncio_detailed(
        plugin=plugin,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
