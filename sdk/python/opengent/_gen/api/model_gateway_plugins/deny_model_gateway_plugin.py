from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_platform_plugin import ModelGatewayPlatformPlugin
from ...types import UNSET, Response, Unset


def _get_kwargs(
    plugin: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/platform/model-gateway/plugins/{plugin}:deny".format(plugin=plugin,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    if response.status_code == 200:
        response_200 = ModelGatewayPlatformPlugin.from_dict(response.json())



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
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    """ 平台禁止模型网关插件

     超级管理员，同步 200。禁止后所有租户都不能启用该插件、不能新建 / 修改它的连接，新请求不再经过它（与租户停用相同，原因为
    `platform_denied`）；租户的启用设置、连接与历史保留，重新允许即恢复。幂等，写跨租户审计 `denyModelGatewayPlugin`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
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
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    """ 平台禁止模型网关插件

     超级管理员，同步 200。禁止后所有租户都不能启用该插件、不能新建 / 修改它的连接，新请求不再经过它（与租户停用相同，原因为
    `platform_denied`）；租户的启用设置、连接与历史保留，重新允许即恢复。幂等，写跨租户审计 `denyModelGatewayPlugin`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPlatformPlugin]
     """


    return sync_detailed(
        plugin=plugin,
client=client,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    """ 平台禁止模型网关插件

     超级管理员，同步 200。禁止后所有租户都不能启用该插件、不能新建 / 修改它的连接，新请求不再经过它（与租户停用相同，原因为
    `platform_denied`）；租户的启用设置、连接与历史保留，重新允许即恢复。幂等，写跨租户审计 `denyModelGatewayPlugin`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPlatformPlugin]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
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
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, ModelGatewayPlatformPlugin]]:
    """ 平台禁止模型网关插件

     超级管理员，同步 200。禁止后所有租户都不能启用该插件、不能新建 / 修改它的连接，新请求不再经过它（与租户停用相同，原因为
    `platform_denied`）；租户的启用设置、连接与历史保留，重新允许即恢复。幂等，写跨租户审计 `denyModelGatewayPlugin`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        plugin (str):  Example: mgp_00000000000000000000000002.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPlatformPlugin]
     """


    return (await asyncio_detailed(
        plugin=plugin,
client=client,
idempotency_key=idempotency_key,

    )).parsed
