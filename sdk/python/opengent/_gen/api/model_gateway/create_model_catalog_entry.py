from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_model_catalog_entry_request import CreateModelCatalogEntryRequest
from ...models.error_body import ErrorBody
from ...models.model_catalog_entry import ModelCatalogEntry
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    body: CreateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/providers/{provider}/models".format(provider=provider,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelCatalogEntry]]:
    if response.status_code == 201:
        response_201 = ModelCatalogEntry.from_dict(response.json())



        return response_201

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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelCatalogEntry]]:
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
    body: CreateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelCatalogEntry]]:
    """ 发布后端模型到模型目录

     租户管理员。`(backend_model, backend_route_ref)` 在连接内唯一；`backend_route_ref` 是外部平台的分组 / 通道引用，自有供应商不使用。
    `model_slug` 是对外模型名，不同连接可以发布同一个 slug。`protocols` 取 `anthropic`、`chat`、`responses`（与 `/m/{protocol}`
    一致）。
    `price` 是每百万 Token 的价格（M6 L 阶段 3），模型网关按请求时的价格估算内部成本并随用量事件保存；省略时该模型的请求不计价。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`（已在目录中）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelCatalogEntryRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelCatalogEntry]]
     """


    kwargs = _get_kwargs(
        provider=provider,
body=body,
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
    body: CreateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelCatalogEntry]]:
    """ 发布后端模型到模型目录

     租户管理员。`(backend_model, backend_route_ref)` 在连接内唯一；`backend_route_ref` 是外部平台的分组 / 通道引用，自有供应商不使用。
    `model_slug` 是对外模型名，不同连接可以发布同一个 slug。`protocols` 取 `anthropic`、`chat`、`responses`（与 `/m/{protocol}`
    一致）。
    `price` 是每百万 Token 的价格（M6 L 阶段 3），模型网关按请求时的价格估算内部成本并随用量事件保存；省略时该模型的请求不计价。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`（已在目录中）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelCatalogEntryRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelCatalogEntry]
     """


    return sync_detailed(
        provider=provider,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelCatalogEntry]]:
    """ 发布后端模型到模型目录

     租户管理员。`(backend_model, backend_route_ref)` 在连接内唯一；`backend_route_ref` 是外部平台的分组 / 通道引用，自有供应商不使用。
    `model_slug` 是对外模型名，不同连接可以发布同一个 slug。`protocols` 取 `anthropic`、`chat`、`responses`（与 `/m/{protocol}`
    一致）。
    `price` 是每百万 Token 的价格（M6 L 阶段 3），模型网关按请求时的价格估算内部成本并随用量事件保存；省略时该模型的请求不计价。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`（已在目录中）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelCatalogEntryRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelCatalogEntry]]
     """


    kwargs = _get_kwargs(
        provider=provider,
body=body,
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
    body: CreateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelCatalogEntry]]:
    """ 发布后端模型到模型目录

     租户管理员。`(backend_model, backend_route_ref)` 在连接内唯一；`backend_route_ref` 是外部平台的分组 / 通道引用，自有供应商不使用。
    `model_slug` 是对外模型名，不同连接可以发布同一个 slug。`protocols` 取 `anthropic`、`chat`、`responses`（与 `/m/{protocol}`
    一致）。
    `price` 是每百万 Token 的价格（M6 L 阶段 3），模型网关按请求时的价格估算内部成本并随用量事件保存；省略时该模型的请求不计价。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`（已在目录中）。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelCatalogEntryRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelCatalogEntry]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
