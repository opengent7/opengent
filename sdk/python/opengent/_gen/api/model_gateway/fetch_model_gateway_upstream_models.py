from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.fetch_model_gateway_upstream_models_request import (
    FetchModelGatewayUpstreamModelsRequest,
)
from ...models.model_gateway_upstream_model_list import ModelGatewayUpstreamModelList
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: FetchModelGatewayUpstreamModelsRequest,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/providers:fetch-models",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    if response.status_code == 200:
        response_200 = ModelGatewayUpstreamModelList.from_dict(response.json())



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

    if response.status_code == 429:
        response_429 = ErrorBody.from_dict(response.json())



        return response_429

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: FetchModelGatewayUpstreamModelsRequest,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    """ 保存前或按当前表单拉取上游模型列表

     租户管理员。支持在保存新供应商前（或编辑未保存地址时）使用瞬态地址与 `api_key`（或已保存的 `provider_id`）经 Gateway 拉取上游模型列表，
    供管理员勾选模型目录。与 `:detect-protocols` 共享双层地址红线校验、租户限流、内存密钥清零与 D-076 脱敏规则，不进入幂等缓存。
    写审计 `fetchModelGatewayUpstreamModels`（只记主机、数量与分类）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`RATE_LIMITED`、`UNAVAIL
    ABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (FetchModelGatewayUpstreamModelsRequest): 保存前或按当前表单拉取上游模型目录的请求（D-124）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: FetchModelGatewayUpstreamModelsRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    """ 保存前或按当前表单拉取上游模型列表

     租户管理员。支持在保存新供应商前（或编辑未保存地址时）使用瞬态地址与 `api_key`（或已保存的 `provider_id`）经 Gateway 拉取上游模型列表，
    供管理员勾选模型目录。与 `:detect-protocols` 共享双层地址红线校验、租户限流、内存密钥清零与 D-076 脱敏规则，不进入幂等缓存。
    写审计 `fetchModelGatewayUpstreamModels`（只记主机、数量与分类）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`RATE_LIMITED`、`UNAVAIL
    ABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (FetchModelGatewayUpstreamModelsRequest): 保存前或按当前表单拉取上游模型目录的请求（D-124）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayUpstreamModelList]
     """


    return sync_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: FetchModelGatewayUpstreamModelsRequest,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    """ 保存前或按当前表单拉取上游模型列表

     租户管理员。支持在保存新供应商前（或编辑未保存地址时）使用瞬态地址与 `api_key`（或已保存的 `provider_id`）经 Gateway 拉取上游模型列表，
    供管理员勾选模型目录。与 `:detect-protocols` 共享双层地址红线校验、租户限流、内存密钥清零与 D-076 脱敏规则，不进入幂等缓存。
    写审计 `fetchModelGatewayUpstreamModels`（只记主机、数量与分类）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`RATE_LIMITED`、`UNAVAIL
    ABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (FetchModelGatewayUpstreamModelsRequest): 保存前或按当前表单拉取上游模型目录的请求（D-124）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: FetchModelGatewayUpstreamModelsRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    """ 保存前或按当前表单拉取上游模型列表

     租户管理员。支持在保存新供应商前（或编辑未保存地址时）使用瞬态地址与 `api_key`（或已保存的 `provider_id`）经 Gateway 拉取上游模型列表，
    供管理员勾选模型目录。与 `:detect-protocols` 共享双层地址红线校验、租户限流、内存密钥清零与 D-076 脱敏规则，不进入幂等缓存。
    写审计 `fetchModelGatewayUpstreamModels`（只记主机、数量与分类）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`RATE_LIMITED`、`UNAVAIL
    ABLE`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (FetchModelGatewayUpstreamModelsRequest): 保存前或按当前表单拉取上游模型目录的请求（D-124）。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayUpstreamModelList]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
