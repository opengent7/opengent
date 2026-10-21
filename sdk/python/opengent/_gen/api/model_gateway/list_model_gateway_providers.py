from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_provider_list import ModelGatewayProviderList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/providers",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayProviderList]]:
    if response.status_code == 200:
        response_200 = ModelGatewayProviderList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayProviderList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayProviderList]]:
    """ 模型网关供应商配置与外部连接列表

     租户管理员（`model_gateway.manage`）。列出自有供应商配置（`plugin_key=opengent`）与外部模型网关连接（CLIProxyAPI / New API /
    Sub2API）；同一类型可以有多条。凭据只返回末 4 位。本阶段只是数据与管理接口，不接入请求路由（plan-model-gateway-plugins.md §5.1、§8）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）、`INVALID_ARGUMENT`（page_token）。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProviderList]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayProviderList]]:
    """ 模型网关供应商配置与外部连接列表

     租户管理员（`model_gateway.manage`）。列出自有供应商配置（`plugin_key=opengent`）与外部模型网关连接（CLIProxyAPI / New API /
    Sub2API）；同一类型可以有多条。凭据只返回末 4 位。本阶段只是数据与管理接口，不接入请求路由（plan-model-gateway-plugins.md §5.1、§8）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）、`INVALID_ARGUMENT`（page_token）。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProviderList]
     """


    return sync_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayProviderList]]:
    """ 模型网关供应商配置与外部连接列表

     租户管理员（`model_gateway.manage`）。列出自有供应商配置（`plugin_key=opengent`）与外部模型网关连接（CLIProxyAPI / New API /
    Sub2API）；同一类型可以有多条。凭据只返回末 4 位。本阶段只是数据与管理接口，不接入请求路由（plan-model-gateway-plugins.md §5.1、§8）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）、`INVALID_ARGUMENT`（page_token）。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProviderList]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayProviderList]]:
    """ 模型网关供应商配置与外部连接列表

     租户管理员（`model_gateway.manage`）。列出自有供应商配置（`plugin_key=opengent`）与外部模型网关连接（CLIProxyAPI / New API /
    Sub2API）；同一类型可以有多条。凭据只返回末 4 位。本阶段只是数据与管理接口，不接入请求路由（plan-model-gateway-plugins.md §5.1、§8）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）、`INVALID_ARGUMENT`（page_token）。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProviderList]
     """


    return (await asyncio_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
