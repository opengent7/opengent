from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_upstream_model_list import ModelGatewayUpstreamModelList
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
        "url": "/model-gateway/providers/{provider}/upstream-models".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    if response.status_code == 200:
        response_200 = ModelGatewayUpstreamModelList.from_dict(response.json())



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
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    """ 读取连接的上游模型目录

     租户管理员。供发布模型目录条目时选择上游模型 ID（不会自动写入模型目录）。与连接测试（`:test`）一样经 Gateway 的内部端点执行：
    Gateway 在租户作用域内读取连接与凭据（凭据只在 Gateway 内存中），调用连接插件的 models 能力（10 秒超时）——自有供应商调用
    供应商的模型列表（Anthropic Models API 或 OpenAI 兼容的 `GET /v1/models`），CLIProxyAPI / New API / Sub2API 以推理凭据调用
    后端的 `GET /v1/models`（管理凭据从不使用）。只返回模型 ID 与可选的显示名、上下文长度，按上游顺序去重，最多 500 条（更多时
    `truncated: true`）；不回显上游原始响应、地址或凭据。读取失败也是 `200`（`items` 为空，带 `error_class`，分类与连接测试相同）。
    写审计 `listModelGatewayProviderUpstreamModels`（参数只有数量与分类）。部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]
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

) -> Optional[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    """ 读取连接的上游模型目录

     租户管理员。供发布模型目录条目时选择上游模型 ID（不会自动写入模型目录）。与连接测试（`:test`）一样经 Gateway 的内部端点执行：
    Gateway 在租户作用域内读取连接与凭据（凭据只在 Gateway 内存中），调用连接插件的 models 能力（10 秒超时）——自有供应商调用
    供应商的模型列表（Anthropic Models API 或 OpenAI 兼容的 `GET /v1/models`），CLIProxyAPI / New API / Sub2API 以推理凭据调用
    后端的 `GET /v1/models`（管理凭据从不使用）。只返回模型 ID 与可选的显示名、上下文长度，按上游顺序去重，最多 500 条（更多时
    `truncated: true`）；不回显上游原始响应、地址或凭据。读取失败也是 `200`（`items` 为空，带 `error_class`，分类与连接测试相同）。
    写审计 `listModelGatewayProviderUpstreamModels`（参数只有数量与分类）。部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayUpstreamModelList]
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

) -> Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    """ 读取连接的上游模型目录

     租户管理员。供发布模型目录条目时选择上游模型 ID（不会自动写入模型目录）。与连接测试（`:test`）一样经 Gateway 的内部端点执行：
    Gateway 在租户作用域内读取连接与凭据（凭据只在 Gateway 内存中），调用连接插件的 models 能力（10 秒超时）——自有供应商调用
    供应商的模型列表（Anthropic Models API 或 OpenAI 兼容的 `GET /v1/models`），CLIProxyAPI / New API / Sub2API 以推理凭据调用
    后端的 `GET /v1/models`（管理凭据从不使用）。只返回模型 ID 与可选的显示名、上下文长度，按上游顺序去重，最多 500 条（更多时
    `truncated: true`）；不回显上游原始响应、地址或凭据。读取失败也是 `200`（`items` 为空，带 `error_class`，分类与连接测试相同）。
    写审计 `listModelGatewayProviderUpstreamModels`（参数只有数量与分类）。部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayUpstreamModelList]]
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

) -> Optional[Union[ErrorBody, ModelGatewayUpstreamModelList]]:
    """ 读取连接的上游模型目录

     租户管理员。供发布模型目录条目时选择上游模型 ID（不会自动写入模型目录）。与连接测试（`:test`）一样经 Gateway 的内部端点执行：
    Gateway 在租户作用域内读取连接与凭据（凭据只在 Gateway 内存中），调用连接插件的 models 能力（10 秒超时）——自有供应商调用
    供应商的模型列表（Anthropic Models API 或 OpenAI 兼容的 `GET /v1/models`），CLIProxyAPI / New API / Sub2API 以推理凭据调用
    后端的 `GET /v1/models`（管理凭据从不使用）。只返回模型 ID 与可选的显示名、上下文长度，按上游顺序去重，最多 500 条（更多时
    `truncated: true`）；不回显上游原始响应、地址或凭据。读取失败也是 `200`（`items` 为空，带 `error_class`，分类与连接测试相同）。
    写审计 `listModelGatewayProviderUpstreamModels`（参数只有数量与分类）。部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayUpstreamModelList]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
