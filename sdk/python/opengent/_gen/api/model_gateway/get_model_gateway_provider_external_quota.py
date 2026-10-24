from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_external_quota import ModelGatewayExternalQuota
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
        "url": "/model-gateway/providers/{provider}/external-quota".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayExternalQuota]]:
    if response.status_code == 200:
        response_200 = ModelGatewayExternalQuota.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayExternalQuota]]:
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

) -> Response[Union[ErrorBody, ModelGatewayExternalQuota]]:
    """ 读取后端上报的额度

     租户管理员。经 Gateway 的内部端点实时读取外部后端自己上报的额度（能力 `quota.read`）：New API 为推理令牌的额度点数
    （`GET /api/usage/token/`），连接确认了 `self` 管理级别时另有管理 PAT 所属用户的钱包余额与已用额度（`GET /api/user/self`，
    `user_quota`；读取失败时 `user_quota_error_class`，不影响 `quota`）；Sub2API 为推理 Key 的额度与速率窗口、分组订阅限额或钱包余额
    （`GET /v1/usage`，美元）；CLIProxyAPI（`dedicated`）为各上游账户从上游响应头观察到的额度水位（`scope: accounts`、`unit:
    signals`）。结果标注
    `source: backend_reported`、原始单位与 `observed_at`，**不用于结算，不写入 OpenGent 账本、不分摊到成员**；不缓存、不轮询。只返回固定的
    白名单字段，不回显后端原始响应、地址与凭据。能力对连接不可用时不调用 Gateway，直接返回 `ok: false` 与分类（`unsupported`、`disabled`、
    `management_not_configured`、`isolation_required`）；读取失败也是 `200`。后端版本与锁定版本不同（或读不到）时照常返回并带
    `warnings: [version_mismatch]`。后端以 401 / 403 拒绝凭据后同一凭据熔断（`management_forbidden`），直到凭据被更新。写审计
    `getModelGatewayProviderExternalQuota`（参数只有能力、结果分类与数量）。部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalQuota]]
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

) -> Optional[Union[ErrorBody, ModelGatewayExternalQuota]]:
    """ 读取后端上报的额度

     租户管理员。经 Gateway 的内部端点实时读取外部后端自己上报的额度（能力 `quota.read`）：New API 为推理令牌的额度点数
    （`GET /api/usage/token/`），连接确认了 `self` 管理级别时另有管理 PAT 所属用户的钱包余额与已用额度（`GET /api/user/self`，
    `user_quota`；读取失败时 `user_quota_error_class`，不影响 `quota`）；Sub2API 为推理 Key 的额度与速率窗口、分组订阅限额或钱包余额
    （`GET /v1/usage`，美元）；CLIProxyAPI（`dedicated`）为各上游账户从上游响应头观察到的额度水位（`scope: accounts`、`unit:
    signals`）。结果标注
    `source: backend_reported`、原始单位与 `observed_at`，**不用于结算，不写入 OpenGent 账本、不分摊到成员**；不缓存、不轮询。只返回固定的
    白名单字段，不回显后端原始响应、地址与凭据。能力对连接不可用时不调用 Gateway，直接返回 `ok: false` 与分类（`unsupported`、`disabled`、
    `management_not_configured`、`isolation_required`）；读取失败也是 `200`。后端版本与锁定版本不同（或读不到）时照常返回并带
    `warnings: [version_mismatch]`。后端以 401 / 403 拒绝凭据后同一凭据熔断（`management_forbidden`），直到凭据被更新。写审计
    `getModelGatewayProviderExternalQuota`（参数只有能力、结果分类与数量）。部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalQuota]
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

) -> Response[Union[ErrorBody, ModelGatewayExternalQuota]]:
    """ 读取后端上报的额度

     租户管理员。经 Gateway 的内部端点实时读取外部后端自己上报的额度（能力 `quota.read`）：New API 为推理令牌的额度点数
    （`GET /api/usage/token/`），连接确认了 `self` 管理级别时另有管理 PAT 所属用户的钱包余额与已用额度（`GET /api/user/self`，
    `user_quota`；读取失败时 `user_quota_error_class`，不影响 `quota`）；Sub2API 为推理 Key 的额度与速率窗口、分组订阅限额或钱包余额
    （`GET /v1/usage`，美元）；CLIProxyAPI（`dedicated`）为各上游账户从上游响应头观察到的额度水位（`scope: accounts`、`unit:
    signals`）。结果标注
    `source: backend_reported`、原始单位与 `observed_at`，**不用于结算，不写入 OpenGent 账本、不分摊到成员**；不缓存、不轮询。只返回固定的
    白名单字段，不回显后端原始响应、地址与凭据。能力对连接不可用时不调用 Gateway，直接返回 `ok: false` 与分类（`unsupported`、`disabled`、
    `management_not_configured`、`isolation_required`）；读取失败也是 `200`。后端版本与锁定版本不同（或读不到）时照常返回并带
    `warnings: [version_mismatch]`。后端以 401 / 403 拒绝凭据后同一凭据熔断（`management_forbidden`），直到凭据被更新。写审计
    `getModelGatewayProviderExternalQuota`（参数只有能力、结果分类与数量）。部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayExternalQuota]]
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

) -> Optional[Union[ErrorBody, ModelGatewayExternalQuota]]:
    """ 读取后端上报的额度

     租户管理员。经 Gateway 的内部端点实时读取外部后端自己上报的额度（能力 `quota.read`）：New API 为推理令牌的额度点数
    （`GET /api/usage/token/`），连接确认了 `self` 管理级别时另有管理 PAT 所属用户的钱包余额与已用额度（`GET /api/user/self`，
    `user_quota`；读取失败时 `user_quota_error_class`，不影响 `quota`）；Sub2API 为推理 Key 的额度与速率窗口、分组订阅限额或钱包余额
    （`GET /v1/usage`，美元）；CLIProxyAPI（`dedicated`）为各上游账户从上游响应头观察到的额度水位（`scope: accounts`、`unit:
    signals`）。结果标注
    `source: backend_reported`、原始单位与 `observed_at`，**不用于结算，不写入 OpenGent 账本、不分摊到成员**；不缓存、不轮询。只返回固定的
    白名单字段，不回显后端原始响应、地址与凭据。能力对连接不可用时不调用 Gateway，直接返回 `ok: false` 与分类（`unsupported`、`disabled`、
    `management_not_configured`、`isolation_required`）；读取失败也是 `200`。后端版本与锁定版本不同（或读不到）时照常返回并带
    `warnings: [version_mismatch]`。后端以 401 / 403 拒绝凭据后同一凭据熔断（`management_forbidden`），直到凭据被更新。写审计
    `getModelGatewayProviderExternalQuota`（参数只有能力、结果分类与数量）。部署未开启模型网关或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（不存在或属于其他租户）、`UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayExternalQuota]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
