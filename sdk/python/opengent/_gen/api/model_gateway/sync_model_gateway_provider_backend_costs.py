from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_backend_cost_sync import ModelGatewayBackendCostSync
from ...models.sync_backend_costs_request import SyncBackendCostsRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    body: SyncBackendCostsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/providers/{provider}:sync-backend-costs".format(provider=provider,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayBackendCostSync]]:
    if response.status_code == 200:
        response_200 = ModelGatewayBackendCostSync.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayBackendCostSync]]:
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
    body: SyncBackendCostsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayBackendCostSync]]:
    """ 同步外部后端上报的实际费用

     租户管理员，只在租户安全策略 `record_backend_cost` 开启时可用（否则
    `INVALID_STATE`，`details.reason=record_backend_cost_disabled`；第 202 项）。
    与 `getModelGatewayProviderReconciliation` 相同地经 Gateway 读取外部后端在日期范围内的逐条请求记录（能力
    `usage.reconcile`，范围规则相同：
    UTC 日期、最多 7 天、最早为今天之前 29 天），按后端请求 ID 找到本租户账本中这个连接的尝试（`llm_attempts.backend_trace_id`，尝试在范围内
    开始），为每条对上的记录写一条后端费用（`cost_source = backend`）：原始单位（New API `quota_points`、Sub2API `usd`）、实际扣除
    （Sub2API `actual_cost`、New API 额度点数）、标准费用（Sub2API）、换算后的美元（Sub2API 即实际扣除；New API 连接打开
    `reconcile_quota_per_unit` 且后端报告了 QuotaPerUnit 时按它换算），以及该尝试的目录估算（报表中标为已冲销，账本中的估算不删除、不改写）。
    同一后端请求只记一条（再次同步更新数字，不重复计算）；没有对上的后端记录不记录。不写入后端，不改变 `llm_usage_events` / 小时汇总与成员可见的
    数字。能力不可用时不调用 Gateway，`ok: false` 与分类；读取失败也是 `200`。写审计 `syncModelGatewayProviderBackendCosts`（参数只有能力、
    结果分类、天数与计数）。错误码：`INVALID_ARGUMENT`（日期范围）、`INVALID_STATE`、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABL
    E`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SyncBackendCostsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayBackendCostSync]]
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
    body: SyncBackendCostsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayBackendCostSync]]:
    """ 同步外部后端上报的实际费用

     租户管理员，只在租户安全策略 `record_backend_cost` 开启时可用（否则
    `INVALID_STATE`，`details.reason=record_backend_cost_disabled`；第 202 项）。
    与 `getModelGatewayProviderReconciliation` 相同地经 Gateway 读取外部后端在日期范围内的逐条请求记录（能力
    `usage.reconcile`，范围规则相同：
    UTC 日期、最多 7 天、最早为今天之前 29 天），按后端请求 ID 找到本租户账本中这个连接的尝试（`llm_attempts.backend_trace_id`，尝试在范围内
    开始），为每条对上的记录写一条后端费用（`cost_source = backend`）：原始单位（New API `quota_points`、Sub2API `usd`）、实际扣除
    （Sub2API `actual_cost`、New API 额度点数）、标准费用（Sub2API）、换算后的美元（Sub2API 即实际扣除；New API 连接打开
    `reconcile_quota_per_unit` 且后端报告了 QuotaPerUnit 时按它换算），以及该尝试的目录估算（报表中标为已冲销，账本中的估算不删除、不改写）。
    同一后端请求只记一条（再次同步更新数字，不重复计算）；没有对上的后端记录不记录。不写入后端，不改变 `llm_usage_events` / 小时汇总与成员可见的
    数字。能力不可用时不调用 Gateway，`ok: false` 与分类；读取失败也是 `200`。写审计 `syncModelGatewayProviderBackendCosts`（参数只有能力、
    结果分类、天数与计数）。错误码：`INVALID_ARGUMENT`（日期范围）、`INVALID_STATE`、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABL
    E`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SyncBackendCostsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayBackendCostSync]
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
    body: SyncBackendCostsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayBackendCostSync]]:
    """ 同步外部后端上报的实际费用

     租户管理员，只在租户安全策略 `record_backend_cost` 开启时可用（否则
    `INVALID_STATE`，`details.reason=record_backend_cost_disabled`；第 202 项）。
    与 `getModelGatewayProviderReconciliation` 相同地经 Gateway 读取外部后端在日期范围内的逐条请求记录（能力
    `usage.reconcile`，范围规则相同：
    UTC 日期、最多 7 天、最早为今天之前 29 天），按后端请求 ID 找到本租户账本中这个连接的尝试（`llm_attempts.backend_trace_id`，尝试在范围内
    开始），为每条对上的记录写一条后端费用（`cost_source = backend`）：原始单位（New API `quota_points`、Sub2API `usd`）、实际扣除
    （Sub2API `actual_cost`、New API 额度点数）、标准费用（Sub2API）、换算后的美元（Sub2API 即实际扣除；New API 连接打开
    `reconcile_quota_per_unit` 且后端报告了 QuotaPerUnit 时按它换算），以及该尝试的目录估算（报表中标为已冲销，账本中的估算不删除、不改写）。
    同一后端请求只记一条（再次同步更新数字，不重复计算）；没有对上的后端记录不记录。不写入后端，不改变 `llm_usage_events` / 小时汇总与成员可见的
    数字。能力不可用时不调用 Gateway，`ok: false` 与分类；读取失败也是 `200`。写审计 `syncModelGatewayProviderBackendCosts`（参数只有能力、
    结果分类、天数与计数）。错误码：`INVALID_ARGUMENT`（日期范围）、`INVALID_STATE`、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABL
    E`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SyncBackendCostsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayBackendCostSync]]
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
    body: SyncBackendCostsRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayBackendCostSync]]:
    """ 同步外部后端上报的实际费用

     租户管理员，只在租户安全策略 `record_backend_cost` 开启时可用（否则
    `INVALID_STATE`，`details.reason=record_backend_cost_disabled`；第 202 项）。
    与 `getModelGatewayProviderReconciliation` 相同地经 Gateway 读取外部后端在日期范围内的逐条请求记录（能力
    `usage.reconcile`，范围规则相同：
    UTC 日期、最多 7 天、最早为今天之前 29 天），按后端请求 ID 找到本租户账本中这个连接的尝试（`llm_attempts.backend_trace_id`，尝试在范围内
    开始），为每条对上的记录写一条后端费用（`cost_source = backend`）：原始单位（New API `quota_points`、Sub2API `usd`）、实际扣除
    （Sub2API `actual_cost`、New API 额度点数）、标准费用（Sub2API）、换算后的美元（Sub2API 即实际扣除；New API 连接打开
    `reconcile_quota_per_unit` 且后端报告了 QuotaPerUnit 时按它换算），以及该尝试的目录估算（报表中标为已冲销，账本中的估算不删除、不改写）。
    同一后端请求只记一条（再次同步更新数字，不重复计算）；没有对上的后端记录不记录。不写入后端，不改变 `llm_usage_events` / 小时汇总与成员可见的
    数字。能力不可用时不调用 Gateway，`ok: false` 与分类；读取失败也是 `200`。写审计 `syncModelGatewayProviderBackendCosts`（参数只有能力、
    结果分类、天数与计数）。错误码：`INVALID_ARGUMENT`（日期范围）、`INVALID_STATE`、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABL
    E`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (SyncBackendCostsRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayBackendCostSync]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
