from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_preset_list import ModelGatewayPresetList
from ...types import UNSET, Response


def _get_kwargs(
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/presets",
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayPresetList]]:
    if response.status_code == 200:
        response_200 = ModelGatewayPresetList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayPresetList]]:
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

) -> Response[Union[ErrorBody, ModelGatewayPresetList]]:
    """ 内置模型供应商与中转站预设模板列表

     租户管理员（`model_gateway.manage`）。返回内置的自有供应商与聚合中转站预设模板（官方厂商与常用中转站，按地区/套餐分组给出
    HTTPS 多协议端点、文档与控制台密钥链接，不含本地回环、个人订阅登录或推广追踪参数，D-125）。新建自有供应商时可一键带入，
    管理员仍可自由修改任意端点或手动添加模型。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPresetList]]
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

) -> Optional[Union[ErrorBody, ModelGatewayPresetList]]:
    """ 内置模型供应商与中转站预设模板列表

     租户管理员（`model_gateway.manage`）。返回内置的自有供应商与聚合中转站预设模板（官方厂商与常用中转站，按地区/套餐分组给出
    HTTPS 多协议端点、文档与控制台密钥链接，不含本地回环、个人订阅登录或推广追踪参数，D-125）。新建自有供应商时可一键带入，
    管理员仍可自由修改任意端点或手动添加模型。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPresetList]
     """


    return sync_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayPresetList]]:
    """ 内置模型供应商与中转站预设模板列表

     租户管理员（`model_gateway.manage`）。返回内置的自有供应商与聚合中转站预设模板（官方厂商与常用中转站，按地区/套餐分组给出
    HTTPS 多协议端点、文档与控制台密钥链接，不含本地回环、个人订阅登录或推广追踪参数，D-125）。新建自有供应商时可一键带入，
    管理员仍可自由修改任意端点或手动添加模型。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPresetList]]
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

) -> Optional[Union[ErrorBody, ModelGatewayPresetList]]:
    """ 内置模型供应商与中转站预设模板列表

     租户管理员（`model_gateway.manage`）。返回内置的自有供应商与聚合中转站预设模板（官方厂商与常用中转站，按地区/套餐分组给出
    HTTPS 多协议端点、文档与控制台密钥链接，不含本地回环、个人订阅登录或推广追踪参数，D-125）。新建自有供应商时可一键带入，
    管理员仍可自由修改任意端点或手动添加模型。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPresetList]
     """


    return (await asyncio_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
