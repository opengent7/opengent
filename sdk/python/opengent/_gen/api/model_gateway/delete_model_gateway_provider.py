from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_provider_deletion import ModelGatewayProviderDeletion
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    delete_managed_keys: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["delete_managed_keys"] = delete_managed_keys


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/model-gateway/providers/{provider}".format(provider=provider,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[Any, ErrorBody, ModelGatewayProviderDeletion]]:
    if response.status_code == 200:
        response_200 = ModelGatewayProviderDeletion.from_dict(response.json())



        return response_200

    if response.status_code == 204:
        response_204 = cast(Any, None)
        return response_204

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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[Any, ErrorBody, ModelGatewayProviderDeletion]]:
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
    delete_managed_keys: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[Any, ErrorBody, ModelGatewayProviderDeletion]]:
    """ 删除模型网关供应商配置或外部连接

     租户管理员。同时删除其账户、模型目录与凭据。被路由组草稿或当前发布版本引用时返回 `CONFLICT`。默认不写后端：OpenGent 托管轮换时在后端新建的
    推理 Key 留在后端（`204`）。`delete_managed_keys=true`（第 186 项）时先经 Gateway 尽力删除连接登记过的、OpenGent 新建的推理 Key
    （`opengent-<连接 ID>-<序号>`；管理员原有的 Key 与其他从未登记的 Key 永远不删除），再删除连接，返回 `200` 与删除结果（删除数、未删除数与
    失败代码；后端版本不是锁定版本时不写入，`version_mismatch`），后端失败不阻止删除连接。需要连接具备能力 `tokens.issue`（与托管轮换相同的
    管理级别），否则 `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`；托管轮换进行中时 `OPERATION_IN_PROGRESS`；部署未开启模型网关时
    `UNAVAILABLE`。
    删除后端 Key 之前连接先被停用；之后 Gateway 不可达或删除连接失败时，连接保持停用（第 331 项）。
    写审计 `deleteModelGatewayProvider`（删除 Key 时另写
    `cleanupModelGatewayProviderManagedKeys`，只有数量与失败代码）。错误码：`PERMISSION_DENIED`、
    `NOT_FOUND`、`CONFLICT`、`MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`、`OPERATION_IN_PROGRESS`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        delete_managed_keys (Union[Unset, bool]):  Default: False.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[Any, ErrorBody, ModelGatewayProviderDeletion]]
     """


    kwargs = _get_kwargs(
        provider=provider,
delete_managed_keys=delete_managed_keys,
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
    delete_managed_keys: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[Any, ErrorBody, ModelGatewayProviderDeletion]]:
    """ 删除模型网关供应商配置或外部连接

     租户管理员。同时删除其账户、模型目录与凭据。被路由组草稿或当前发布版本引用时返回 `CONFLICT`。默认不写后端：OpenGent 托管轮换时在后端新建的
    推理 Key 留在后端（`204`）。`delete_managed_keys=true`（第 186 项）时先经 Gateway 尽力删除连接登记过的、OpenGent 新建的推理 Key
    （`opengent-<连接 ID>-<序号>`；管理员原有的 Key 与其他从未登记的 Key 永远不删除），再删除连接，返回 `200` 与删除结果（删除数、未删除数与
    失败代码；后端版本不是锁定版本时不写入，`version_mismatch`），后端失败不阻止删除连接。需要连接具备能力 `tokens.issue`（与托管轮换相同的
    管理级别），否则 `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`；托管轮换进行中时 `OPERATION_IN_PROGRESS`；部署未开启模型网关时
    `UNAVAILABLE`。
    删除后端 Key 之前连接先被停用；之后 Gateway 不可达或删除连接失败时，连接保持停用（第 331 项）。
    写审计 `deleteModelGatewayProvider`（删除 Key 时另写
    `cleanupModelGatewayProviderManagedKeys`，只有数量与失败代码）。错误码：`PERMISSION_DENIED`、
    `NOT_FOUND`、`CONFLICT`、`MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`、`OPERATION_IN_PROGRESS`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        delete_managed_keys (Union[Unset, bool]):  Default: False.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[Any, ErrorBody, ModelGatewayProviderDeletion]
     """


    return sync_detailed(
        provider=provider,
client=client,
delete_managed_keys=delete_managed_keys,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    delete_managed_keys: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[Any, ErrorBody, ModelGatewayProviderDeletion]]:
    """ 删除模型网关供应商配置或外部连接

     租户管理员。同时删除其账户、模型目录与凭据。被路由组草稿或当前发布版本引用时返回 `CONFLICT`。默认不写后端：OpenGent 托管轮换时在后端新建的
    推理 Key 留在后端（`204`）。`delete_managed_keys=true`（第 186 项）时先经 Gateway 尽力删除连接登记过的、OpenGent 新建的推理 Key
    （`opengent-<连接 ID>-<序号>`；管理员原有的 Key 与其他从未登记的 Key 永远不删除），再删除连接，返回 `200` 与删除结果（删除数、未删除数与
    失败代码；后端版本不是锁定版本时不写入，`version_mismatch`），后端失败不阻止删除连接。需要连接具备能力 `tokens.issue`（与托管轮换相同的
    管理级别），否则 `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`；托管轮换进行中时 `OPERATION_IN_PROGRESS`；部署未开启模型网关时
    `UNAVAILABLE`。
    删除后端 Key 之前连接先被停用；之后 Gateway 不可达或删除连接失败时，连接保持停用（第 331 项）。
    写审计 `deleteModelGatewayProvider`（删除 Key 时另写
    `cleanupModelGatewayProviderManagedKeys`，只有数量与失败代码）。错误码：`PERMISSION_DENIED`、
    `NOT_FOUND`、`CONFLICT`、`MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`、`OPERATION_IN_PROGRESS`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        delete_managed_keys (Union[Unset, bool]):  Default: False.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[Any, ErrorBody, ModelGatewayProviderDeletion]]
     """


    kwargs = _get_kwargs(
        provider=provider,
delete_managed_keys=delete_managed_keys,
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
    delete_managed_keys: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[Any, ErrorBody, ModelGatewayProviderDeletion]]:
    """ 删除模型网关供应商配置或外部连接

     租户管理员。同时删除其账户、模型目录与凭据。被路由组草稿或当前发布版本引用时返回 `CONFLICT`。默认不写后端：OpenGent 托管轮换时在后端新建的
    推理 Key 留在后端（`204`）。`delete_managed_keys=true`（第 186 项）时先经 Gateway 尽力删除连接登记过的、OpenGent 新建的推理 Key
    （`opengent-<连接 ID>-<序号>`；管理员原有的 Key 与其他从未登记的 Key 永远不删除），再删除连接，返回 `200` 与删除结果（删除数、未删除数与
    失败代码；后端版本不是锁定版本时不写入，`version_mismatch`），后端失败不阻止删除连接。需要连接具备能力 `tokens.issue`（与托管轮换相同的
    管理级别），否则 `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`；托管轮换进行中时 `OPERATION_IN_PROGRESS`；部署未开启模型网关时
    `UNAVAILABLE`。
    删除后端 Key 之前连接先被停用；之后 Gateway 不可达或删除连接失败时，连接保持停用（第 331 项）。
    写审计 `deleteModelGatewayProvider`（删除 Key 时另写
    `cleanupModelGatewayProviderManagedKeys`，只有数量与失败代码）。错误码：`PERMISSION_DENIED`、
    `NOT_FOUND`、`CONFLICT`、`MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`、`OPERATION_IN_PROGRESS`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        delete_managed_keys (Union[Unset, bool]):  Default: False.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[Any, ErrorBody, ModelGatewayProviderDeletion]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
delete_managed_keys=delete_managed_keys,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
