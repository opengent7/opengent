from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_provider_settings import ModelProviderSettings
from ...types import UNSET, Response


def _get_kwargs(
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-provider-settings",
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelProviderSettings]]:
    if response.status_code == 200:
        response_200 = ModelProviderSettings.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelProviderSettings]]:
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

) -> Response[Union[ErrorBody, ModelProviderSettings]]:
    """ 模型供应商设置

     租户管理员（第 233 项）：是否记住最近一次连通性测试的结果并定期自动测试。默认关闭：`testModelProvider` 的结果只在响应中返回，
    不保存，列表里没有状态。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelProviderSettings]]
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

) -> Optional[Union[ErrorBody, ModelProviderSettings]]:
    """ 模型供应商设置

     租户管理员（第 233 项）：是否记住最近一次连通性测试的结果并定期自动测试。默认关闭：`testModelProvider` 的结果只在响应中返回，
    不保存，列表里没有状态。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelProviderSettings]
     """


    return sync_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelProviderSettings]]:
    """ 模型供应商设置

     租户管理员（第 233 项）：是否记住最近一次连通性测试的结果并定期自动测试。默认关闭：`testModelProvider` 的结果只在响应中返回，
    不保存，列表里没有状态。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelProviderSettings]]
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

) -> Optional[Union[ErrorBody, ModelProviderSettings]]:
    """ 模型供应商设置

     租户管理员（第 233 项）：是否记住最近一次连通性测试的结果并定期自动测试。默认关闭：`testModelProvider` 的结果只在响应中返回，
    不保存，列表里没有状态。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelProviderSettings]
     """


    return (await asyncio_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
