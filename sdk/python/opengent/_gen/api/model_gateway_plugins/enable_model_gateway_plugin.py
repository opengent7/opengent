from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_tenant_plugin import ModelGatewayTenantPlugin
from ...types import UNSET, Response, Unset


def _get_kwargs(
    plugin: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/plugins/{plugin}:enable".format(plugin=plugin,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayTenantPlugin]]:
    if response.status_code == 200:
        response_200 = ModelGatewayTenantPlugin.from_dict(response.json())



        return response_200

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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayTenantPlugin]]:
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayTenantPlugin]]:
    """ 为本租户启用模型网关插件

     租户管理员，同步 200，返回插件的租户视图。只有平台允许的插件可以启用（否则 `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`）。幂等：已启用时
    不改变状态，仍写审计 `enableModelGatewayPlugin`（参数带 `changed`）。启用后可以新建 / 修改该插件的连接，已发布路由组中该插件的成员
    在下一个请求起参与路由。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayTenantPlugin]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayTenantPlugin]]:
    """ 为本租户启用模型网关插件

     租户管理员，同步 200，返回插件的租户视图。只有平台允许的插件可以启用（否则 `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`）。幂等：已启用时
    不改变状态，仍写审计 `enableModelGatewayPlugin`（参数带 `changed`）。启用后可以新建 / 修改该插件的连接，已发布路由组中该插件的成员
    在下一个请求起参与路由。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayTenantPlugin]
     """


    return sync_detailed(
        plugin=plugin,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayTenantPlugin]]:
    """ 为本租户启用模型网关插件

     租户管理员，同步 200，返回插件的租户视图。只有平台允许的插件可以启用（否则 `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`）。幂等：已启用时
    不改变状态，仍写审计 `enableModelGatewayPlugin`（参数带 `changed`）。启用后可以新建 / 修改该插件的连接，已发布路由组中该插件的成员
    在下一个请求起参与路由。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayTenantPlugin]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayTenantPlugin]]:
    """ 为本租户启用模型网关插件

     租户管理员，同步 200，返回插件的租户视图。只有平台允许的插件可以启用（否则 `MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`）。幂等：已启用时
    不改变状态，仍写审计 `enableModelGatewayPlugin`（参数带 `changed`）。启用后可以新建 / 修改该插件的连接，已发布路由组中该插件的成员
    在下一个请求起参与路由。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`MODEL_GATEWAY_PLUGIN_NOT_ALLOWED`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayTenantPlugin]
     """


    return (await asyncio_detailed(
        plugin=plugin,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
