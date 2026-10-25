from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_connection_test_result import (
    ModelGatewayConnectionTestResult,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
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
        "url": "/model-providers/{provider}:test".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayConnectionTestResult]]:
    if response.status_code == 200:
        response_200 = ModelGatewayConnectionTestResult.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayConnectionTestResult]]:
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayConnectionTestResult]]:
    r""" 测试模型供应商连通性

     租户管理员（需求文档 §10.2.9\"状态（连通性测试）\"）。控制面没有到供应商的出站路径，也不持有真实 Key：测试经 Gateway 代换监听的
    内部端点执行，Gateway 在租户作用域内读取供应商并解密 Key（只在 Gateway 内存中），以与代换路径相同的认证方式请求一次模型列表
    （Anthropic `GET {base_url}/v1/models`，OpenAI 兼容 `GET {base_url}/models`，10 秒超时，不跟随重定向）。响应只有结果分类与耗时，
    不回显上游正文、地址或凭据；测试失败也是 `200`（`ok: false` 与 `error_class`：`auth`、`rate_limited`、`upstream_http`、
    `upstream_unreachable`、`timeout`、`no_address`（地址指向链路本地或云元数据地址）、`internal`）。直接注入方式的供应商同样经 Gateway
    测试。写审计 `testModelProvider`。`updateModelProviderSettings` 的 `auto_test` 开启时同时把结果保存为供应商的 `last_test`。
    部署没有配置 Gateway 代换监听或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mdp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayConnectionTestResult]]
     """


    kwargs = _get_kwargs(
        provider=provider,
idempotency_key=idempotency_key,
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayConnectionTestResult]]:
    r""" 测试模型供应商连通性

     租户管理员（需求文档 §10.2.9\"状态（连通性测试）\"）。控制面没有到供应商的出站路径，也不持有真实 Key：测试经 Gateway 代换监听的
    内部端点执行，Gateway 在租户作用域内读取供应商并解密 Key（只在 Gateway 内存中），以与代换路径相同的认证方式请求一次模型列表
    （Anthropic `GET {base_url}/v1/models`，OpenAI 兼容 `GET {base_url}/models`，10 秒超时，不跟随重定向）。响应只有结果分类与耗时，
    不回显上游正文、地址或凭据；测试失败也是 `200`（`ok: false` 与 `error_class`：`auth`、`rate_limited`、`upstream_http`、
    `upstream_unreachable`、`timeout`、`no_address`（地址指向链路本地或云元数据地址）、`internal`）。直接注入方式的供应商同样经 Gateway
    测试。写审计 `testModelProvider`。`updateModelProviderSettings` 的 `auto_test` 开启时同时把结果保存为供应商的 `last_test`。
    部署没有配置 Gateway 代换监听或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mdp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayConnectionTestResult]
     """


    return sync_detailed(
        provider=provider,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayConnectionTestResult]]:
    r""" 测试模型供应商连通性

     租户管理员（需求文档 §10.2.9\"状态（连通性测试）\"）。控制面没有到供应商的出站路径，也不持有真实 Key：测试经 Gateway 代换监听的
    内部端点执行，Gateway 在租户作用域内读取供应商并解密 Key（只在 Gateway 内存中），以与代换路径相同的认证方式请求一次模型列表
    （Anthropic `GET {base_url}/v1/models`，OpenAI 兼容 `GET {base_url}/models`，10 秒超时，不跟随重定向）。响应只有结果分类与耗时，
    不回显上游正文、地址或凭据；测试失败也是 `200`（`ok: false` 与 `error_class`：`auth`、`rate_limited`、`upstream_http`、
    `upstream_unreachable`、`timeout`、`no_address`（地址指向链路本地或云元数据地址）、`internal`）。直接注入方式的供应商同样经 Gateway
    测试。写审计 `testModelProvider`。`updateModelProviderSettings` 的 `auto_test` 开启时同时把结果保存为供应商的 `last_test`。
    部署没有配置 Gateway 代换监听或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mdp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayConnectionTestResult]]
     """


    kwargs = _get_kwargs(
        provider=provider,
idempotency_key=idempotency_key,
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayConnectionTestResult]]:
    r""" 测试模型供应商连通性

     租户管理员（需求文档 §10.2.9\"状态（连通性测试）\"）。控制面没有到供应商的出站路径，也不持有真实 Key：测试经 Gateway 代换监听的
    内部端点执行，Gateway 在租户作用域内读取供应商并解密 Key（只在 Gateway 内存中），以与代换路径相同的认证方式请求一次模型列表
    （Anthropic `GET {base_url}/v1/models`，OpenAI 兼容 `GET {base_url}/models`，10 秒超时，不跟随重定向）。响应只有结果分类与耗时，
    不回显上游正文、地址或凭据；测试失败也是 `200`（`ok: false` 与 `error_class`：`auth`、`rate_limited`、`upstream_http`、
    `upstream_unreachable`、`timeout`、`no_address`（地址指向链路本地或云元数据地址）、`internal`）。直接注入方式的供应商同样经 Gateway
    测试。写审计 `testModelProvider`。`updateModelProviderSettings` 的 `auto_test` 开启时同时把结果保存为供应商的 `last_test`。
    部署没有配置 Gateway 代换监听或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mdp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayConnectionTestResult]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
