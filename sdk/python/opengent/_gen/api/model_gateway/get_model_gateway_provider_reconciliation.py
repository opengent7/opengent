import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_reconciliation import ModelGatewayReconciliation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    provider: str,
    *,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    json_from_: Union[Unset, str] = UNSET
    if not isinstance(from_, Unset):
        json_from_ = from_.isoformat()
    params["from"] = json_from_

    json_to: Union[Unset, str] = UNSET
    if not isinstance(to, Unset):
        json_to = to.isoformat()
    params["to"] = json_to


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/model-gateway/providers/{provider}/reconciliation".format(provider=provider,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayReconciliation]]:
    if response.status_code == 200:
        response_200 = ModelGatewayReconciliation.from_dict(response.json())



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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayReconciliation]]:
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
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayReconciliation]]:
    """ 生成连接的对账报告

     租户管理员。经 Gateway 实时读取外部后端在日期范围内的逐条请求记录（能力 `usage.reconcile`：New API 需要 `self` 级别，读 PAT 所属用户的消费日志
    `GET /api/log/self`，`dedicated` 时读全部用户 `GET /api/log/`；Sub2API 需要 `dedicated` 级别，读连接分组的管理员用量 `GET
    /api/v1/admin/usage`），
    与本租户账本中该连接的尝试记录按后端请求 ID（`backend_trace_id`）逐条比对，给出差异报告：一致（`matched`）、后端缺失（`missing_on_backend`：
    OpenGent 记录了成功的尝试，后端没有记录）、OpenGent 缺失（`missing_in_opengent`）、Token 不一致（`token_mismatch`；输入 Token
    允许后端把缓存
    Token 计入）、费用不一致（`cost_mismatch`，只在后端单位为美元时比较 OpenGent 的目录估算与后端的标准费用，相差超过 1% 且超过 0.000001；
    New API 连接打开 `reconcile_quota_per_unit` 时按后端报告的 QuotaPerUnit 把额度点数换算为美元后同样比较）。New API 连接的
    `reconcile_scope: current_token` 只读连接当前推理令牌的记录（`notes` 带 `rotated_tokens_missing`）。另计没有
    后端请求 ID 的尝试（`untraced`）、后端没有记录的失败尝试（`not_billed`，后端只记录计费的请求）与没有参与比较的记录（`not_compared`：读取截断、
    范围之外开始的尝试或刚刚开始的尝试）。计数总是完整的；差异最多列出 200 条（最近的在前，`differences_truncated`）。后端记录最多读取 1000 条、账本
    尝试最多 5000 条，更多时只比较读到的时间段（`compared_since`）。差异只有后端请求 ID、OpenGent 的请求 / 尝试 ID、时间、模型与两边的数字，没有正文、
    成员、项目与实例。只读：**从不更正 OpenGent 账本**，不写入后端，不缓存、不轮询。能力不可用时不调用 Gateway，`ok: false` 与分类；读取失败也是
    `200`。写审计
    `getModelGatewayProviderReconciliation`（参数只有能力、结果分类、天数、各项计数与是否截断）。错误码：`INVALID_ARGUMENT`（日期范围）、
    `PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayReconciliation]]
     """


    kwargs = _get_kwargs(
        provider=provider,
from_=from_,
to=to,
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
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayReconciliation]]:
    """ 生成连接的对账报告

     租户管理员。经 Gateway 实时读取外部后端在日期范围内的逐条请求记录（能力 `usage.reconcile`：New API 需要 `self` 级别，读 PAT 所属用户的消费日志
    `GET /api/log/self`，`dedicated` 时读全部用户 `GET /api/log/`；Sub2API 需要 `dedicated` 级别，读连接分组的管理员用量 `GET
    /api/v1/admin/usage`），
    与本租户账本中该连接的尝试记录按后端请求 ID（`backend_trace_id`）逐条比对，给出差异报告：一致（`matched`）、后端缺失（`missing_on_backend`：
    OpenGent 记录了成功的尝试，后端没有记录）、OpenGent 缺失（`missing_in_opengent`）、Token 不一致（`token_mismatch`；输入 Token
    允许后端把缓存
    Token 计入）、费用不一致（`cost_mismatch`，只在后端单位为美元时比较 OpenGent 的目录估算与后端的标准费用，相差超过 1% 且超过 0.000001；
    New API 连接打开 `reconcile_quota_per_unit` 时按后端报告的 QuotaPerUnit 把额度点数换算为美元后同样比较）。New API 连接的
    `reconcile_scope: current_token` 只读连接当前推理令牌的记录（`notes` 带 `rotated_tokens_missing`）。另计没有
    后端请求 ID 的尝试（`untraced`）、后端没有记录的失败尝试（`not_billed`，后端只记录计费的请求）与没有参与比较的记录（`not_compared`：读取截断、
    范围之外开始的尝试或刚刚开始的尝试）。计数总是完整的；差异最多列出 200 条（最近的在前，`differences_truncated`）。后端记录最多读取 1000 条、账本
    尝试最多 5000 条，更多时只比较读到的时间段（`compared_since`）。差异只有后端请求 ID、OpenGent 的请求 / 尝试 ID、时间、模型与两边的数字，没有正文、
    成员、项目与实例。只读：**从不更正 OpenGent 账本**，不写入后端，不缓存、不轮询。能力不可用时不调用 Gateway，`ok: false` 与分类；读取失败也是
    `200`。写审计
    `getModelGatewayProviderReconciliation`（参数只有能力、结果分类、天数、各项计数与是否截断）。错误码：`INVALID_ARGUMENT`（日期范围）、
    `PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayReconciliation]
     """


    return sync_detailed(
        provider=provider,
client=client,
from_=from_,
to=to,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    provider: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayReconciliation]]:
    """ 生成连接的对账报告

     租户管理员。经 Gateway 实时读取外部后端在日期范围内的逐条请求记录（能力 `usage.reconcile`：New API 需要 `self` 级别，读 PAT 所属用户的消费日志
    `GET /api/log/self`，`dedicated` 时读全部用户 `GET /api/log/`；Sub2API 需要 `dedicated` 级别，读连接分组的管理员用量 `GET
    /api/v1/admin/usage`），
    与本租户账本中该连接的尝试记录按后端请求 ID（`backend_trace_id`）逐条比对，给出差异报告：一致（`matched`）、后端缺失（`missing_on_backend`：
    OpenGent 记录了成功的尝试，后端没有记录）、OpenGent 缺失（`missing_in_opengent`）、Token 不一致（`token_mismatch`；输入 Token
    允许后端把缓存
    Token 计入）、费用不一致（`cost_mismatch`，只在后端单位为美元时比较 OpenGent 的目录估算与后端的标准费用，相差超过 1% 且超过 0.000001；
    New API 连接打开 `reconcile_quota_per_unit` 时按后端报告的 QuotaPerUnit 把额度点数换算为美元后同样比较）。New API 连接的
    `reconcile_scope: current_token` 只读连接当前推理令牌的记录（`notes` 带 `rotated_tokens_missing`）。另计没有
    后端请求 ID 的尝试（`untraced`）、后端没有记录的失败尝试（`not_billed`，后端只记录计费的请求）与没有参与比较的记录（`not_compared`：读取截断、
    范围之外开始的尝试或刚刚开始的尝试）。计数总是完整的；差异最多列出 200 条（最近的在前，`differences_truncated`）。后端记录最多读取 1000 条、账本
    尝试最多 5000 条，更多时只比较读到的时间段（`compared_since`）。差异只有后端请求 ID、OpenGent 的请求 / 尝试 ID、时间、模型与两边的数字，没有正文、
    成员、项目与实例。只读：**从不更正 OpenGent 账本**，不写入后端，不缓存、不轮询。能力不可用时不调用 Gateway，`ok: false` 与分类；读取失败也是
    `200`。写审计
    `getModelGatewayProviderReconciliation`（参数只有能力、结果分类、天数、各项计数与是否截断）。错误码：`INVALID_ARGUMENT`（日期范围）、
    `PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayReconciliation]]
     """


    kwargs = _get_kwargs(
        provider=provider,
from_=from_,
to=to,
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
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayReconciliation]]:
    """ 生成连接的对账报告

     租户管理员。经 Gateway 实时读取外部后端在日期范围内的逐条请求记录（能力 `usage.reconcile`：New API 需要 `self` 级别，读 PAT 所属用户的消费日志
    `GET /api/log/self`，`dedicated` 时读全部用户 `GET /api/log/`；Sub2API 需要 `dedicated` 级别，读连接分组的管理员用量 `GET
    /api/v1/admin/usage`），
    与本租户账本中该连接的尝试记录按后端请求 ID（`backend_trace_id`）逐条比对，给出差异报告：一致（`matched`）、后端缺失（`missing_on_backend`：
    OpenGent 记录了成功的尝试，后端没有记录）、OpenGent 缺失（`missing_in_opengent`）、Token 不一致（`token_mismatch`；输入 Token
    允许后端把缓存
    Token 计入）、费用不一致（`cost_mismatch`，只在后端单位为美元时比较 OpenGent 的目录估算与后端的标准费用，相差超过 1% 且超过 0.000001；
    New API 连接打开 `reconcile_quota_per_unit` 时按后端报告的 QuotaPerUnit 把额度点数换算为美元后同样比较）。New API 连接的
    `reconcile_scope: current_token` 只读连接当前推理令牌的记录（`notes` 带 `rotated_tokens_missing`）。另计没有
    后端请求 ID 的尝试（`untraced`）、后端没有记录的失败尝试（`not_billed`，后端只记录计费的请求）与没有参与比较的记录（`not_compared`：读取截断、
    范围之外开始的尝试或刚刚开始的尝试）。计数总是完整的；差异最多列出 200 条（最近的在前，`differences_truncated`）。后端记录最多读取 1000 条、账本
    尝试最多 5000 条，更多时只比较读到的时间段（`compared_since`）。差异只有后端请求 ID、OpenGent 的请求 / 尝试 ID、时间、模型与两边的数字，没有正文、
    成员、项目与实例。只读：**从不更正 OpenGent 账本**，不写入后端，不缓存、不轮询。能力不可用时不调用 Gateway，`ok: false` 与分类；读取失败也是
    `200`。写审计
    `getModelGatewayProviderReconciliation`（参数只有能力、结果分类、天数、各项计数与是否截断）。错误码：`INVALID_ARGUMENT`（日期范围）、
    `PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayReconciliation]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
from_=from_,
to=to,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
