from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.publish_model_route_group_request import PublishModelRouteGroupRequest
from ...models.publish_model_route_group_response import PublishModelRouteGroupResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    route_group: str,
    *,
    body: PublishModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-route-groups/{route_group}:publish".format(route_group=route_group,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, PublishModelRouteGroupResponse]]:
    if response.status_code == 200:
        response_200 = PublishModelRouteGroupResponse.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, PublishModelRouteGroupResponse]]:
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
    body: PublishModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, PublishModelRouteGroupResponse]]:
    """ 发布路由组

     租户管理员。校验 `expected_version` 等于当前 `draft_version`（否则 `CONFLICT`，并发发布只有一个成功）；校验每个成员的连接存在且启用、
    项目范围覆盖路由组的项目范围、模型目录条目启用且支持所选协议（否则 `INVALID_STATE`，`details.member_index` 指出成员）；然后在同一事务内
    生成不可变的发布版本（完整的策略与成员快照，不含凭据）并切换发布指针。已停用的路由组要先启用。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (PublishModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PublishModelRouteGroupResponse]]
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
    body: PublishModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, PublishModelRouteGroupResponse]]:
    """ 发布路由组

     租户管理员。校验 `expected_version` 等于当前 `draft_version`（否则 `CONFLICT`，并发发布只有一个成功）；校验每个成员的连接存在且启用、
    项目范围覆盖路由组的项目范围、模型目录条目启用且支持所选协议（否则 `INVALID_STATE`，`details.member_index` 指出成员）；然后在同一事务内
    生成不可变的发布版本（完整的策略与成员快照，不含凭据）并切换发布指针。已停用的路由组要先启用。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (PublishModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PublishModelRouteGroupResponse]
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
    body: PublishModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, PublishModelRouteGroupResponse]]:
    """ 发布路由组

     租户管理员。校验 `expected_version` 等于当前 `draft_version`（否则 `CONFLICT`，并发发布只有一个成功）；校验每个成员的连接存在且启用、
    项目范围覆盖路由组的项目范围、模型目录条目启用且支持所选协议（否则 `INVALID_STATE`，`details.member_index` 指出成员）；然后在同一事务内
    生成不可变的发布版本（完整的策略与成员快照，不含凭据）并切换发布指针。已停用的路由组要先启用。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (PublishModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PublishModelRouteGroupResponse]]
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
    body: PublishModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, PublishModelRouteGroupResponse]]:
    """ 发布路由组

     租户管理员。校验 `expected_version` 等于当前 `draft_version`（否则 `CONFLICT`，并发发布只有一个成功）；校验每个成员的连接存在且启用、
    项目范围覆盖路由组的项目范围、模型目录条目启用且支持所选协议（否则 `INVALID_STATE`，`details.member_index` 指出成员）；然后在同一事务内
    生成不可变的发布版本（完整的策略与成员快照，不含凭据）并切换发布指针。已停用的路由组要先启用。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (PublishModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PublishModelRouteGroupResponse]
     """


    return (await asyncio_detailed(
        route_group=route_group,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
