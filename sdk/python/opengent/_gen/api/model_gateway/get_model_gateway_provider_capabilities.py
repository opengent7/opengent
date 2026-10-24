from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_provider_capabilities import (
    ModelGatewayProviderCapabilities,
)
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
        "url": "/model-gateway/providers/{provider}/capabilities".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayProviderCapabilities]]:
    if response.status_code == 200:
        response_200 = ModelGatewayProviderCapabilities.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayProviderCapabilities]]:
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

) -> Response[Union[ErrorBody, ModelGatewayProviderCapabilities]]:
    r""" 读取连接的有效能力

     租户管理员。逐项给出连接的推理与管理能力（plan-model-gateway-plugins.md §6.1.1）：有效 = 插件 manifest 声明 ∩ 锁定版本已验证 ∩ 本租户
    启用 ∩
    连接具备的管理级别。管理能力按统一词表列出（`quota.read`、`usage.read`、`usage.reconcile`、`pricing.read`、`accounts.read`、
    `routes.read`、`routes.write`、`tokens.issue`、`oauth`），插件不提供的也列出（`not_offered`），不以缺项表示不支持。`tier`
    是能力需要的
    级别：`inference` 用推理凭据读后端的\"自身\"端点，`self` 需要后端只授予一个用户的凭据，`dedicated` 需要全局管理凭据与专属后端。外部连接总有
    `inference` 级别；管理级别（`management_scope`）为 `self` 且最近一次级别探测为 `ok` 时另有 `self` 级别；`dedicated` 另需平台允许该插件的
    专属管理、租户已确认且连接不指向平台自带的后端（具备时同时具备 `self`）。只读控制面
    数据，不调用 Gateway 与后端，不写审计。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProviderCapabilities]]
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

) -> Optional[Union[ErrorBody, ModelGatewayProviderCapabilities]]:
    r""" 读取连接的有效能力

     租户管理员。逐项给出连接的推理与管理能力（plan-model-gateway-plugins.md §6.1.1）：有效 = 插件 manifest 声明 ∩ 锁定版本已验证 ∩ 本租户
    启用 ∩
    连接具备的管理级别。管理能力按统一词表列出（`quota.read`、`usage.read`、`usage.reconcile`、`pricing.read`、`accounts.read`、
    `routes.read`、`routes.write`、`tokens.issue`、`oauth`），插件不提供的也列出（`not_offered`），不以缺项表示不支持。`tier`
    是能力需要的
    级别：`inference` 用推理凭据读后端的\"自身\"端点，`self` 需要后端只授予一个用户的凭据，`dedicated` 需要全局管理凭据与专属后端。外部连接总有
    `inference` 级别；管理级别（`management_scope`）为 `self` 且最近一次级别探测为 `ok` 时另有 `self` 级别；`dedicated` 另需平台允许该插件的
    专属管理、租户已确认且连接不指向平台自带的后端（具备时同时具备 `self`）。只读控制面
    数据，不调用 Gateway 与后端，不写审计。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProviderCapabilities]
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

) -> Response[Union[ErrorBody, ModelGatewayProviderCapabilities]]:
    r""" 读取连接的有效能力

     租户管理员。逐项给出连接的推理与管理能力（plan-model-gateway-plugins.md §6.1.1）：有效 = 插件 manifest 声明 ∩ 锁定版本已验证 ∩ 本租户
    启用 ∩
    连接具备的管理级别。管理能力按统一词表列出（`quota.read`、`usage.read`、`usage.reconcile`、`pricing.read`、`accounts.read`、
    `routes.read`、`routes.write`、`tokens.issue`、`oauth`），插件不提供的也列出（`not_offered`），不以缺项表示不支持。`tier`
    是能力需要的
    级别：`inference` 用推理凭据读后端的\"自身\"端点，`self` 需要后端只授予一个用户的凭据，`dedicated` 需要全局管理凭据与专属后端。外部连接总有
    `inference` 级别；管理级别（`management_scope`）为 `self` 且最近一次级别探测为 `ok` 时另有 `self` 级别；`dedicated` 另需平台允许该插件的
    专属管理、租户已确认且连接不指向平台自带的后端（具备时同时具备 `self`）。只读控制面
    数据，不调用 Gateway 与后端，不写审计。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayProviderCapabilities]]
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

) -> Optional[Union[ErrorBody, ModelGatewayProviderCapabilities]]:
    r""" 读取连接的有效能力

     租户管理员。逐项给出连接的推理与管理能力（plan-model-gateway-plugins.md §6.1.1）：有效 = 插件 manifest 声明 ∩ 锁定版本已验证 ∩ 本租户
    启用 ∩
    连接具备的管理级别。管理能力按统一词表列出（`quota.read`、`usage.read`、`usage.reconcile`、`pricing.read`、`accounts.read`、
    `routes.read`、`routes.write`、`tokens.issue`、`oauth`），插件不提供的也列出（`not_offered`），不以缺项表示不支持。`tier`
    是能力需要的
    级别：`inference` 用推理凭据读后端的\"自身\"端点，`self` 需要后端只授予一个用户的凭据，`dedicated` 需要全局管理凭据与专属后端。外部连接总有
    `inference` 级别；管理级别（`management_scope`）为 `self` 且最近一次级别探测为 `ok` 时另有 `self` 级别；`dedicated` 另需平台允许该插件的
    专属管理、租户已确认且连接不指向平台自带的后端（具备时同时具备 `self`）。只读控制面
    数据，不调用 Gateway 与后端，不写审计。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayProviderCapabilities]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
