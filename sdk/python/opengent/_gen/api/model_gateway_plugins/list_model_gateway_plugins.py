from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_tenant_plugin_list import ModelGatewayTenantPluginList
from ...types import UNSET, Response


def _get_kwargs(
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/plugins",
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayTenantPluginList]]:
    if response.status_code == 200:
        response_200 = ModelGatewayTenantPluginList.from_dict(response.json())



        return response_200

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayTenantPluginList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayTenantPluginList]]:
    """ 本租户的模型网关插件目录

     租户管理员。平台注册的全部插件（自有内核 `opengent` 与外部 connector `cliproxyapi`、`litellm`、`new-api`、`sub2api`），每个插件带
    manifest（版本、契约、能力、凭据用途、协议、构建期摘要 `sha256`）、兼容性记录（锁定的后端版本与已知情况）、平台状态、本租户的
    启用状态与有效能力。有效能力 = manifest 声明 ∩ 锁定版本已验证 ∩ 本租户可用；未验证或插件不可用的能力为 `unsupported` 并给出原因。
    租户没有设置过时取默认值：`opengent` 启用，外部 connector 停用（迁移时已有连接的插件记为启用）。目录很小，不分页。
    错误码：`PERMISSION_DENIED`。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayTenantPluginList]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayTenantPluginList]]:
    """ 本租户的模型网关插件目录

     租户管理员。平台注册的全部插件（自有内核 `opengent` 与外部 connector `cliproxyapi`、`litellm`、`new-api`、`sub2api`），每个插件带
    manifest（版本、契约、能力、凭据用途、协议、构建期摘要 `sha256`）、兼容性记录（锁定的后端版本与已知情况）、平台状态、本租户的
    启用状态与有效能力。有效能力 = manifest 声明 ∩ 锁定版本已验证 ∩ 本租户可用；未验证或插件不可用的能力为 `unsupported` 并给出原因。
    租户没有设置过时取默认值：`opengent` 启用，外部 connector 停用（迁移时已有连接的插件记为启用）。目录很小，不分页。
    错误码：`PERMISSION_DENIED`。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayTenantPluginList]
     """


    return sync_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayTenantPluginList]]:
    """ 本租户的模型网关插件目录

     租户管理员。平台注册的全部插件（自有内核 `opengent` 与外部 connector `cliproxyapi`、`litellm`、`new-api`、`sub2api`），每个插件带
    manifest（版本、契约、能力、凭据用途、协议、构建期摘要 `sha256`）、兼容性记录（锁定的后端版本与已知情况）、平台状态、本租户的
    启用状态与有效能力。有效能力 = manifest 声明 ∩ 锁定版本已验证 ∩ 本租户可用；未验证或插件不可用的能力为 `unsupported` 并给出原因。
    租户没有设置过时取默认值：`opengent` 启用，外部 connector 停用（迁移时已有连接的插件记为启用）。目录很小，不分页。
    错误码：`PERMISSION_DENIED`。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayTenantPluginList]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayTenantPluginList]]:
    """ 本租户的模型网关插件目录

     租户管理员。平台注册的全部插件（自有内核 `opengent` 与外部 connector `cliproxyapi`、`litellm`、`new-api`、`sub2api`），每个插件带
    manifest（版本、契约、能力、凭据用途、协议、构建期摘要 `sha256`）、兼容性记录（锁定的后端版本与已知情况）、平台状态、本租户的
    启用状态与有效能力。有效能力 = manifest 声明 ∩ 锁定版本已验证 ∩ 本租户可用；未验证或插件不可用的能力为 `unsupported` 并给出原因。
    租户没有设置过时取默认值：`opengent` 启用，外部 connector 停用（迁移时已有连接的插件记为启用）。目录很小，不分页。
    错误码：`PERMISSION_DENIED`。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayTenantPluginList]
     """


    return (await asyncio_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
