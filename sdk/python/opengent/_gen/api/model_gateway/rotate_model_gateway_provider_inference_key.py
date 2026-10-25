from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_gateway_operation import ModelGatewayOperation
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
        "url": "/model-gateway/providers/{provider}:rotate-inference-key".format(provider=provider,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayOperation]]:
    if response.status_code == 202:
        response_202 = ModelGatewayOperation.from_dict(response.json())



        return response_202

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayOperation]]:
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

) -> Response[Union[ErrorBody, ModelGatewayOperation]]:
    """ 托管轮换外部连接的推理 Key

     租户管理员。连接必须具备能力 `tokens.issue`（CLIProxyAPI：`dedicated` 级别的管理密钥；New API：`self` 级别的普通用户 PAT，另需勾选
    `api_key:reveal`，级别探测确认后才具备，产品决定 159；Sub2API 0.2.16 不提供），否则 `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`
    （`details.reason` 为能力不可用的原因，或 `shared_backend`：跨租户唯一性检查发现冲突）。写入一个操作（`202`，`pending`）并放入后台任务；
    同一连接同时只有一个进行中的操作（`OPERATION_IN_PROGRESS`）。任务经 Gateway 依次：读后端当前的推理 Key（后端版本不是锁定版本时拒绝写入，
    `version_mismatch`；找不到时 `old_key_not_found`，不新建任何东西）→ 登记托管对象 → 在后端新建 `opengent-<连接 ID>-<序号>`
    （CLIProxyAPI：`access.api-keys` 带 `If-Match` 追加；New API：沿用旧令牌的分组、额度、有效期与限制新建令牌并读出 Key）→ 用新 Key 做推理
    探测 → 存入连接的推理密钥（Secret Box；轮换期间 Key 被手动修改时不覆盖，`connection_changed`）→ 删除旧 Key（连接的
    `rotation_delete_original_key` 为 `false` 时第一次轮换不删除管理员原有的 Key，警告 `original_key_kept`）。任何一步失败时旧 Key 照常
    可用、已新建的 Key 被清理（清理失败时下次轮换重试，警告 `cleanup_pending`），操作以失败代码结束；删除旧 Key 失败时操作成功并带警告
    `old_key_not_revoked`。只写入、删除登记过的托管对象；新 Key 从不返回、不记录。写审计 `rotateModelGatewayProviderInferenceKey`
    （请求）与 `completeModelGatewayKeyRotation`（结果，系统主体，只有状态、失败代码、警告与清理数）。部署未开启模型网关时 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`、`OPERATION_IN_PROGRESS`、`
    UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayOperation]]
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

) -> Optional[Union[ErrorBody, ModelGatewayOperation]]:
    """ 托管轮换外部连接的推理 Key

     租户管理员。连接必须具备能力 `tokens.issue`（CLIProxyAPI：`dedicated` 级别的管理密钥；New API：`self` 级别的普通用户 PAT，另需勾选
    `api_key:reveal`，级别探测确认后才具备，产品决定 159；Sub2API 0.2.16 不提供），否则 `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`
    （`details.reason` 为能力不可用的原因，或 `shared_backend`：跨租户唯一性检查发现冲突）。写入一个操作（`202`，`pending`）并放入后台任务；
    同一连接同时只有一个进行中的操作（`OPERATION_IN_PROGRESS`）。任务经 Gateway 依次：读后端当前的推理 Key（后端版本不是锁定版本时拒绝写入，
    `version_mismatch`；找不到时 `old_key_not_found`，不新建任何东西）→ 登记托管对象 → 在后端新建 `opengent-<连接 ID>-<序号>`
    （CLIProxyAPI：`access.api-keys` 带 `If-Match` 追加；New API：沿用旧令牌的分组、额度、有效期与限制新建令牌并读出 Key）→ 用新 Key 做推理
    探测 → 存入连接的推理密钥（Secret Box；轮换期间 Key 被手动修改时不覆盖，`connection_changed`）→ 删除旧 Key（连接的
    `rotation_delete_original_key` 为 `false` 时第一次轮换不删除管理员原有的 Key，警告 `original_key_kept`）。任何一步失败时旧 Key 照常
    可用、已新建的 Key 被清理（清理失败时下次轮换重试，警告 `cleanup_pending`），操作以失败代码结束；删除旧 Key 失败时操作成功并带警告
    `old_key_not_revoked`。只写入、删除登记过的托管对象；新 Key 从不返回、不记录。写审计 `rotateModelGatewayProviderInferenceKey`
    （请求）与 `completeModelGatewayKeyRotation`（结果，系统主体，只有状态、失败代码、警告与清理数）。部署未开启模型网关时 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`、`OPERATION_IN_PROGRESS`、`
    UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayOperation]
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

) -> Response[Union[ErrorBody, ModelGatewayOperation]]:
    """ 托管轮换外部连接的推理 Key

     租户管理员。连接必须具备能力 `tokens.issue`（CLIProxyAPI：`dedicated` 级别的管理密钥；New API：`self` 级别的普通用户 PAT，另需勾选
    `api_key:reveal`，级别探测确认后才具备，产品决定 159；Sub2API 0.2.16 不提供），否则 `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`
    （`details.reason` 为能力不可用的原因，或 `shared_backend`：跨租户唯一性检查发现冲突）。写入一个操作（`202`，`pending`）并放入后台任务；
    同一连接同时只有一个进行中的操作（`OPERATION_IN_PROGRESS`）。任务经 Gateway 依次：读后端当前的推理 Key（后端版本不是锁定版本时拒绝写入，
    `version_mismatch`；找不到时 `old_key_not_found`，不新建任何东西）→ 登记托管对象 → 在后端新建 `opengent-<连接 ID>-<序号>`
    （CLIProxyAPI：`access.api-keys` 带 `If-Match` 追加；New API：沿用旧令牌的分组、额度、有效期与限制新建令牌并读出 Key）→ 用新 Key 做推理
    探测 → 存入连接的推理密钥（Secret Box；轮换期间 Key 被手动修改时不覆盖，`connection_changed`）→ 删除旧 Key（连接的
    `rotation_delete_original_key` 为 `false` 时第一次轮换不删除管理员原有的 Key，警告 `original_key_kept`）。任何一步失败时旧 Key 照常
    可用、已新建的 Key 被清理（清理失败时下次轮换重试，警告 `cleanup_pending`），操作以失败代码结束；删除旧 Key 失败时操作成功并带警告
    `old_key_not_revoked`。只写入、删除登记过的托管对象；新 Key 从不返回、不记录。写审计 `rotateModelGatewayProviderInferenceKey`
    （请求）与 `completeModelGatewayKeyRotation`（结果，系统主体，只有状态、失败代码、警告与清理数）。部署未开启模型网关时 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`、`OPERATION_IN_PROGRESS`、`
    UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayOperation]]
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

) -> Optional[Union[ErrorBody, ModelGatewayOperation]]:
    """ 托管轮换外部连接的推理 Key

     租户管理员。连接必须具备能力 `tokens.issue`（CLIProxyAPI：`dedicated` 级别的管理密钥；New API：`self` 级别的普通用户 PAT，另需勾选
    `api_key:reveal`，级别探测确认后才具备，产品决定 159；Sub2API 0.2.16 不提供），否则 `MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`
    （`details.reason` 为能力不可用的原因，或 `shared_backend`：跨租户唯一性检查发现冲突）。写入一个操作（`202`，`pending`）并放入后台任务；
    同一连接同时只有一个进行中的操作（`OPERATION_IN_PROGRESS`）。任务经 Gateway 依次：读后端当前的推理 Key（后端版本不是锁定版本时拒绝写入，
    `version_mismatch`；找不到时 `old_key_not_found`，不新建任何东西）→ 登记托管对象 → 在后端新建 `opengent-<连接 ID>-<序号>`
    （CLIProxyAPI：`access.api-keys` 带 `If-Match` 追加；New API：沿用旧令牌的分组、额度、有效期与限制新建令牌并读出 Key）→ 用新 Key 做推理
    探测 → 存入连接的推理密钥（Secret Box；轮换期间 Key 被手动修改时不覆盖，`connection_changed`）→ 删除旧 Key（连接的
    `rotation_delete_original_key` 为 `false` 时第一次轮换不删除管理员原有的 Key，警告 `original_key_kept`）。任何一步失败时旧 Key 照常
    可用、已新建的 Key 被清理（清理失败时下次轮换重试，警告 `cleanup_pending`），操作以失败代码结束；删除旧 Key 失败时操作成功并带警告
    `old_key_not_revoked`。只写入、删除登记过的托管对象；新 Key 从不返回、不记录。写审计 `rotateModelGatewayProviderInferenceKey`
    （请求）与 `completeModelGatewayKeyRotation`（结果，系统主体，只有状态、失败代码、警告与清理数）。部署未开启模型网关时 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`、`OPERATION_IN_PROGRESS`、`
    UNAVAILABLE`。

    Args:
        provider (str):  Example: mgw_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayOperation]
     """


    return (await asyncio_detailed(
        provider=provider,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
