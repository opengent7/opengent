from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_platform_plugin_list import ModelGatewayPlatformPluginList
from ...types import UNSET, Response


def _get_kwargs(
    
) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/model-gateway/plugins",
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayPlatformPluginList]]:
    if response.status_code == 200:
        response_200 = ModelGatewayPlatformPluginList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayPlatformPluginList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, ModelGatewayPlatformPluginList]]:
    """ 平台模型网关插件目录

     超级管理员。平台注册的全部插件：manifest 与构建期摘要（进程启动时已校验，不一致时控制面与 Gateway 拒绝启动）、兼容性记录、
    平台状态与有该插件连接的租户数。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPlatformPluginList]]
     """


    kwargs = _get_kwargs(
        
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, ModelGatewayPlatformPluginList]]:
    """ 平台模型网关插件目录

     超级管理员。平台注册的全部插件：manifest 与构建期摘要（进程启动时已校验，不一致时控制面与 Gateway 拒绝启动）、兼容性记录、
    平台状态与有该插件连接的租户数。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPlatformPluginList]
     """


    return sync_detailed(
        client=client,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, ModelGatewayPlatformPluginList]]:
    """ 平台模型网关插件目录

     超级管理员。平台注册的全部插件：manifest 与构建期摘要（进程启动时已校验，不一致时控制面与 Gateway 拒绝启动）、兼容性记录、
    平台状态与有该插件连接的租户数。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPlatformPluginList]]
     """


    kwargs = _get_kwargs(
        
    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, ModelGatewayPlatformPluginList]]:
    """ 平台模型网关插件目录

     超级管理员。平台注册的全部插件：manifest 与构建期摘要（进程启动时已校验，不一致时控制面与 Gateway 拒绝启动）、兼容性记录、
    平台状态与有该插件连接的租户数。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPlatformPluginList]
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
