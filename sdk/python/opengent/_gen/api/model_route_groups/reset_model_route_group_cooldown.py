from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.reset_model_route_group_cooldown_request import (
    ResetModelRouteGroupCooldownRequest,
)
from ...models.reset_model_route_group_cooldown_response import (
    ResetModelRouteGroupCooldownResponse,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    route_group: str,
    *,
    body: ResetModelRouteGroupCooldownRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-route-groups/{route_group}:reset-cooldown".format(route_group=route_group,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ResetModelRouteGroupCooldownResponse]]:
    if response.status_code == 200:
        response_200 = ResetModelRouteGroupCooldownResponse.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ResetModelRouteGroupCooldownResponse]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    route_group: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: ResetModelRouteGroupCooldownRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ResetModelRouteGroupCooldownResponse]]:
    """ 重置路由组成员或账户的运行态冷却

     租户管理员（`model_route_group.manage`）。清除当前已发布路由组在 Gateway 内存中的冷却记录、连续慢启动计数与限流沉底状态，
    可选重置 `drain` 策略游标（D-125）。可通过请求体按 `member_id`、`provider_id`、`account_id`、`backend_model` 或 `protocol`
    缩小清理范围（已提供的筛选字段不可为空白）；
    筛选条件必须命中该路由组已发布版本的成员与账户（不允许借道清理其他路由组或未引用连接的运行态）。
    可选传入 `expected_revision_id` 作为前置条件，若当前发布版本已变更则返回 `409 CONFLICT`。
    写派发前与终态关联审计（`resetModelRouteGroupCooldownDispatch` / `resetModelRouteGroupCooldown`）。
    未发布的路由组返回 `INVALID_STATE`；Gateway 未启用或不可达返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (ResetModelRouteGroupCooldownRequest): 可选筛选条件；为空时清除该路由组当前发布版本全部成员与账户的冷却、慢启动与沉底状态。当
            `drain_only=true` 时仅重置 `drain` 游标而不清除任何冷却状态。可传 `expected_revision_id` 与
            `expected_gateway_instance_id` 防止并发发布或命中其他 Gateway 副本时产生误判。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ResetModelRouteGroupCooldownResponse]]
     """


    kwargs = _get_kwargs(
        route_group=route_group,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    route_group: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: ResetModelRouteGroupCooldownRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ResetModelRouteGroupCooldownResponse]]:
    """ 重置路由组成员或账户的运行态冷却

     租户管理员（`model_route_group.manage`）。清除当前已发布路由组在 Gateway 内存中的冷却记录、连续慢启动计数与限流沉底状态，
    可选重置 `drain` 策略游标（D-125）。可通过请求体按 `member_id`、`provider_id`、`account_id`、`backend_model` 或 `protocol`
    缩小清理范围（已提供的筛选字段不可为空白）；
    筛选条件必须命中该路由组已发布版本的成员与账户（不允许借道清理其他路由组或未引用连接的运行态）。
    可选传入 `expected_revision_id` 作为前置条件，若当前发布版本已变更则返回 `409 CONFLICT`。
    写派发前与终态关联审计（`resetModelRouteGroupCooldownDispatch` / `resetModelRouteGroupCooldown`）。
    未发布的路由组返回 `INVALID_STATE`；Gateway 未启用或不可达返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (ResetModelRouteGroupCooldownRequest): 可选筛选条件；为空时清除该路由组当前发布版本全部成员与账户的冷却、慢启动与沉底状态。当
            `drain_only=true` 时仅重置 `drain` 游标而不清除任何冷却状态。可传 `expected_revision_id` 与
            `expected_gateway_instance_id` 防止并发发布或命中其他 Gateway 副本时产生误判。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ResetModelRouteGroupCooldownResponse]
     """


    return sync_detailed(
        route_group=route_group,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    route_group: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: ResetModelRouteGroupCooldownRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ResetModelRouteGroupCooldownResponse]]:
    """ 重置路由组成员或账户的运行态冷却

     租户管理员（`model_route_group.manage`）。清除当前已发布路由组在 Gateway 内存中的冷却记录、连续慢启动计数与限流沉底状态，
    可选重置 `drain` 策略游标（D-125）。可通过请求体按 `member_id`、`provider_id`、`account_id`、`backend_model` 或 `protocol`
    缩小清理范围（已提供的筛选字段不可为空白）；
    筛选条件必须命中该路由组已发布版本的成员与账户（不允许借道清理其他路由组或未引用连接的运行态）。
    可选传入 `expected_revision_id` 作为前置条件，若当前发布版本已变更则返回 `409 CONFLICT`。
    写派发前与终态关联审计（`resetModelRouteGroupCooldownDispatch` / `resetModelRouteGroupCooldown`）。
    未发布的路由组返回 `INVALID_STATE`；Gateway 未启用或不可达返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (ResetModelRouteGroupCooldownRequest): 可选筛选条件；为空时清除该路由组当前发布版本全部成员与账户的冷却、慢启动与沉底状态。当
            `drain_only=true` 时仅重置 `drain` 游标而不清除任何冷却状态。可传 `expected_revision_id` 与
            `expected_gateway_instance_id` 防止并发发布或命中其他 Gateway 副本时产生误判。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ResetModelRouteGroupCooldownResponse]]
     """


    kwargs = _get_kwargs(
        route_group=route_group,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    route_group: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: ResetModelRouteGroupCooldownRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ResetModelRouteGroupCooldownResponse]]:
    """ 重置路由组成员或账户的运行态冷却

     租户管理员（`model_route_group.manage`）。清除当前已发布路由组在 Gateway 内存中的冷却记录、连续慢启动计数与限流沉底状态，
    可选重置 `drain` 策略游标（D-125）。可通过请求体按 `member_id`、`provider_id`、`account_id`、`backend_model` 或 `protocol`
    缩小清理范围（已提供的筛选字段不可为空白）；
    筛选条件必须命中该路由组已发布版本的成员与账户（不允许借道清理其他路由组或未引用连接的运行态）。
    可选传入 `expected_revision_id` 作为前置条件，若当前发布版本已变更则返回 `409 CONFLICT`。
    写派发前与终态关联审计（`resetModelRouteGroupCooldownDispatch` / `resetModelRouteGroupCooldown`）。
    未发布的路由组返回 `INVALID_STATE`；Gateway 未启用或不可达返回 `UNAVAILABLE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (ResetModelRouteGroupCooldownRequest): 可选筛选条件；为空时清除该路由组当前发布版本全部成员与账户的冷却、慢启动与沉底状态。当
            `drain_only=true` 时仅重置 `drain` 游标而不清除任何冷却状态。可传 `expected_revision_id` 与
            `expected_gateway_instance_id` 防止并发发布或命中其他 Gateway 副本时产生误判。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ResetModelRouteGroupCooldownResponse]
     """


    return (await asyncio_detailed(
        route_group=route_group,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
