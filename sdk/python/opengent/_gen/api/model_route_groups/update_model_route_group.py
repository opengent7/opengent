from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.model_route_group import ModelRouteGroup
from ...models.update_model_route_group_request import UpdateModelRouteGroupRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    route_group: str,
    *,
    body: UpdateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/model-route-groups/{route_group}".format(route_group=route_group,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelRouteGroup]]:
    if response.status_code == 200:
        response_200 = ModelRouteGroup.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelRouteGroup]]:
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
    body: UpdateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelRouteGroup]]:
    """ 修改路由组草稿或状态

     租户管理员。省略的字段不修改；提供 `members` 时整体替换草稿成员。每次修改递增 `draft_version`；提供 `expected_version` 时要求等于当前
    `draft_version`，否则 `CONFLICT`。草稿修改不影响当前发布版本，需再次发布。`status`：`disabled` 停用；`published` / `draft` 重新启用
    （有发布版本时为 `published`，否则为
    `draft`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelRouteGroup]]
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
    body: UpdateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelRouteGroup]]:
    """ 修改路由组草稿或状态

     租户管理员。省略的字段不修改；提供 `members` 时整体替换草稿成员。每次修改递增 `draft_version`；提供 `expected_version` 时要求等于当前
    `draft_version`，否则 `CONFLICT`。草稿修改不影响当前发布版本，需再次发布。`status`：`disabled` 停用；`published` / `draft` 重新启用
    （有发布版本时为 `published`，否则为
    `draft`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelRouteGroup]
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
    body: UpdateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelRouteGroup]]:
    """ 修改路由组草稿或状态

     租户管理员。省略的字段不修改；提供 `members` 时整体替换草稿成员。每次修改递增 `draft_version`；提供 `expected_version` 时要求等于当前
    `draft_version`，否则 `CONFLICT`。草稿修改不影响当前发布版本，需再次发布。`status`：`disabled` 停用；`published` / `draft` 重新启用
    （有发布版本时为 `published`，否则为
    `draft`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelRouteGroup]]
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
    body: UpdateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelRouteGroup]]:
    """ 修改路由组草稿或状态

     租户管理员。省略的字段不修改；提供 `members` 时整体替换草稿成员。每次修改递增 `draft_version`；提供 `expected_version` 时要求等于当前
    `draft_version`，否则 `CONFLICT`。草稿修改不影响当前发布版本，需再次发布。`status`：`disabled` 停用；`published` / `draft` 重新启用
    （有发布版本时为 `published`，否则为
    `draft`）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`、`UNAVAILABLE`。

    Args:
        route_group (str):  Example: mrg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelRouteGroup]
     """


    return (await asyncio_detailed(
        route_group=route_group,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
