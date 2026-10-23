from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_model_sync import ModelGatewayModelSync
from ...types import UNSET, Response


def _get_kwargs(
    provider: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/providers/{provider}/model-sync".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayModelSync]]:
    if response.status_code == 200:
        response_200 = ModelGatewayModelSync.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayModelSync]]:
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
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayModelSync]]:
    r""" 连接的模型同步状态

     租户管理员。返回上次同步的时间与结果，以及按上次成功读取的上游模型列表实时计算的\"上游有、目录没有\"的模型（`addable`，按上游顺序）：
    管理员添加目录条目后不需要重新同步即从列表中消失。从未成功同步时 `addable` 为空、省略 `models_checked_at`。不调用 Gateway。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayModelSync]]
     """


    kwargs = _get_kwargs(
        provider=provider,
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
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayModelSync]]:
    r""" 连接的模型同步状态

     租户管理员。返回上次同步的时间与结果，以及按上次成功读取的上游模型列表实时计算的\"上游有、目录没有\"的模型（`addable`，按上游顺序）：
    管理员添加目录条目后不需要重新同步即从列表中消失。从未成功同步时 `addable` 为空、省略 `models_checked_at`。不调用 Gateway。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayModelSync]
     """


    return sync_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayModelSync]]:
    r""" 连接的模型同步状态

     租户管理员。返回上次同步的时间与结果，以及按上次成功读取的上游模型列表实时计算的\"上游有、目录没有\"的模型（`addable`，按上游顺序）：
    管理员添加目录条目后不需要重新同步即从列表中消失。从未成功同步时 `addable` 为空、省略 `models_checked_at`。不调用 Gateway。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayModelSync]]
     """


    kwargs = _get_kwargs(
        provider=provider,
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
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayModelSync]]:
    r""" 连接的模型同步状态

     租户管理员。返回上次同步的时间与结果，以及按上次成功读取的上游模型列表实时计算的\"上游有、目录没有\"的模型（`addable`，按上游顺序）：
    管理员添加目录条目后不需要重新同步即从列表中消失。从未成功同步时 `addable` 为空、省略 `models_checked_at`。不调用 Gateway。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayModelSync]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
