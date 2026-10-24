from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_model_sync import ModelGatewayModelSync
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
        "url": "/model-gateway/providers/{provider}:sync-models".format(provider=provider,),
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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayModelSync]]:
    r""" 立即同步连接的上游模型列表

     租户管理员。与定期同步（`model_sync: on` 的连接每 `model_gateway.model_sync_interval`，默认 6 小时）执行同一过程，不要求连接开启
    定期同步：经 Gateway 的内部端点读取上游模型列表（同 `upstream-models`），记录 `last_synced_at` 与 `last_sync_result`。同步**不新增**
    目录条目——\"上游有、目录没有\"的模型在 `addable` 中列出，由管理员确认后添加；连接开启 `auto_disable_missing` 时，把仍启用、但上游列表中
    已没有对应 `backend_model` 的目录条目设为停用（`disabled_reason: upstream_missing`，停用的条目不再参与路由），每个条目写一条审计
    `autoDisableModelCatalogEntry` 并给租户管理员发站内通知（连接开启 `notify_email` 时另发邮件）。上游列表被截断（多于 500 个）时始终不自动停用；
    为空时只有连接开启 `disable_on_empty_list` 才停用（`auto_disable_skipped`）。
    上游重新出现的模型不会自动启用。读取失败也是 `200`（`result` 为失败分类），不改动任何目录条目。写审计
    `syncModelGatewayProviderModels`（参数只有结果与数量）。部署未开启模型网关时返回 `UNAVAILABLE`；Gateway 不可达时记录
    `gateway_unavailable` 并返回
    `UNAVAILABLE`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayModelSync]]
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

) -> Optional[Union[ErrorBody, ModelGatewayModelSync]]:
    r""" 立即同步连接的上游模型列表

     租户管理员。与定期同步（`model_sync: on` 的连接每 `model_gateway.model_sync_interval`，默认 6 小时）执行同一过程，不要求连接开启
    定期同步：经 Gateway 的内部端点读取上游模型列表（同 `upstream-models`），记录 `last_synced_at` 与 `last_sync_result`。同步**不新增**
    目录条目——\"上游有、目录没有\"的模型在 `addable` 中列出，由管理员确认后添加；连接开启 `auto_disable_missing` 时，把仍启用、但上游列表中
    已没有对应 `backend_model` 的目录条目设为停用（`disabled_reason: upstream_missing`，停用的条目不再参与路由），每个条目写一条审计
    `autoDisableModelCatalogEntry` 并给租户管理员发站内通知（连接开启 `notify_email` 时另发邮件）。上游列表被截断（多于 500 个）时始终不自动停用；
    为空时只有连接开启 `disable_on_empty_list` 才停用（`auto_disable_skipped`）。
    上游重新出现的模型不会自动启用。读取失败也是 `200`（`result` 为失败分类），不改动任何目录条目。写审计
    `syncModelGatewayProviderModels`（参数只有结果与数量）。部署未开启模型网关时返回 `UNAVAILABLE`；Gateway 不可达时记录
    `gateway_unavailable` 并返回
    `UNAVAILABLE`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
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
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayModelSync]]:
    r""" 立即同步连接的上游模型列表

     租户管理员。与定期同步（`model_sync: on` 的连接每 `model_gateway.model_sync_interval`，默认 6 小时）执行同一过程，不要求连接开启
    定期同步：经 Gateway 的内部端点读取上游模型列表（同 `upstream-models`），记录 `last_synced_at` 与 `last_sync_result`。同步**不新增**
    目录条目——\"上游有、目录没有\"的模型在 `addable` 中列出，由管理员确认后添加；连接开启 `auto_disable_missing` 时，把仍启用、但上游列表中
    已没有对应 `backend_model` 的目录条目设为停用（`disabled_reason: upstream_missing`，停用的条目不再参与路由），每个条目写一条审计
    `autoDisableModelCatalogEntry` 并给租户管理员发站内通知（连接开启 `notify_email` 时另发邮件）。上游列表被截断（多于 500 个）时始终不自动停用；
    为空时只有连接开启 `disable_on_empty_list` 才停用（`auto_disable_skipped`）。
    上游重新出现的模型不会自动启用。读取失败也是 `200`（`result` 为失败分类），不改动任何目录条目。写审计
    `syncModelGatewayProviderModels`（参数只有结果与数量）。部署未开启模型网关时返回 `UNAVAILABLE`；Gateway 不可达时记录
    `gateway_unavailable` 并返回
    `UNAVAILABLE`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayModelSync]]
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

) -> Optional[Union[ErrorBody, ModelGatewayModelSync]]:
    r""" 立即同步连接的上游模型列表

     租户管理员。与定期同步（`model_sync: on` 的连接每 `model_gateway.model_sync_interval`，默认 6 小时）执行同一过程，不要求连接开启
    定期同步：经 Gateway 的内部端点读取上游模型列表（同 `upstream-models`），记录 `last_synced_at` 与 `last_sync_result`。同步**不新增**
    目录条目——\"上游有、目录没有\"的模型在 `addable` 中列出，由管理员确认后添加；连接开启 `auto_disable_missing` 时，把仍启用、但上游列表中
    已没有对应 `backend_model` 的目录条目设为停用（`disabled_reason: upstream_missing`，停用的条目不再参与路由），每个条目写一条审计
    `autoDisableModelCatalogEntry` 并给租户管理员发站内通知（连接开启 `notify_email` 时另发邮件）。上游列表被截断（多于 500 个）时始终不自动停用；
    为空时只有连接开启 `disable_on_empty_list` 才停用（`auto_disable_skipped`）。
    上游重新出现的模型不会自动启用。读取失败也是 `200`（`result` 为失败分类），不改动任何目录条目。写审计
    `syncModelGatewayProviderModels`（参数只有结果与数量）。部署未开启模型网关时返回 `UNAVAILABLE`；Gateway 不可达时记录
    `gateway_unavailable` 并返回
    `UNAVAILABLE`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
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
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
