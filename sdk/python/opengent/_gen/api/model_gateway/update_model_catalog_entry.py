from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_catalog_entry import ModelCatalogEntry
from ...models.update_model_catalog_entry_request import UpdateModelCatalogEntryRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    model: str,
    *,
    body: UpdateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/model-gateway/providers/{provider}/models/{model}".format(provider=provider,model=model,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelCatalogEntry]]:
    if response.status_code == 200:
        response_200 = ModelCatalogEntry.from_dict(response.json())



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
    model: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelCatalogEntry]]:
    """ 修改模型目录条目

     租户管理员。`backend_model` 与 `backend_route_ref` 是条目的身份，不能修改；`context_tokens` 为 0 表示未知；`price`
    整体替换价格，`clear_price`
    删除价格（只影响之后的请求，已记录的用量保留当时的价格快照）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        model (str):  Example: mce_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelCatalogEntryRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelCatalogEntry]]
     """


    kwargs = _get_kwargs(
        provider=provider,
model=model,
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
    model: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelCatalogEntry]]:
    """ 修改模型目录条目

     租户管理员。`backend_model` 与 `backend_route_ref` 是条目的身份，不能修改；`context_tokens` 为 0 表示未知；`price`
    整体替换价格，`clear_price`
    删除价格（只影响之后的请求，已记录的用量保留当时的价格快照）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        model (str):  Example: mce_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelCatalogEntryRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelCatalogEntry]
     """


    return sync_detailed(
        provider=provider,
model=model,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    model: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelCatalogEntry]]:
    """ 修改模型目录条目

     租户管理员。`backend_model` 与 `backend_route_ref` 是条目的身份，不能修改；`context_tokens` 为 0 表示未知；`price`
    整体替换价格，`clear_price`
    删除价格（只影响之后的请求，已记录的用量保留当时的价格快照）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        model (str):  Example: mce_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelCatalogEntryRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelCatalogEntry]]
     """


    kwargs = _get_kwargs(
        provider=provider,
model=model,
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
    model: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateModelCatalogEntryRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelCatalogEntry]]:
    """ 修改模型目录条目

     租户管理员。`backend_model` 与 `backend_route_ref` 是条目的身份，不能修改；`context_tokens` 为 0 表示未知；`price`
    整体替换价格，`clear_price`
    删除价格（只影响之后的请求，已记录的用量保留当时的价格快照）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        model (str):  Example: mce_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelCatalogEntryRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelCatalogEntry]
     """


    return (await asyncio_detailed(
        provider=provider,
model=model,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
