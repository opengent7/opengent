from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_model_route_group_request import CreateModelRouteGroupRequest
from ...models.error_body import ErrorBody
from ...models.model_route_group import ModelRouteGroup
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-route-groups",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelRouteGroup]]:
    if response.status_code == 201:
        response_201 = ModelRouteGroup.from_dict(response.json())



        return response_201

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
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelRouteGroup]]:
    """ 新建路由组草稿

     租户管理员。`name` 与 `model_slug` 在租户内唯一。`members` 的顺序即优先级（`order` 策略按顺序尝试，最多 20 个）；成员引用的
    连接必须属于本租户，`(backend_model, backend_route_ref)` 必须在该连接的模型目录中且支持所选协议。草稿不参与请求路由，发布后生效。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（名称或模型名已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelRouteGroup]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelRouteGroup]]:
    """ 新建路由组草稿

     租户管理员。`name` 与 `model_slug` 在租户内唯一。`members` 的顺序即优先级（`order` 策略按顺序尝试，最多 20 个）；成员引用的
    连接必须属于本租户，`(backend_model, backend_route_ref)` 必须在该连接的模型目录中且支持所选协议。草稿不参与请求路由，发布后生效。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（名称或模型名已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelRouteGroup]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelRouteGroup]]:
    """ 新建路由组草稿

     租户管理员。`name` 与 `model_slug` 在租户内唯一。`members` 的顺序即优先级（`order` 策略按顺序尝试，最多 20 个）；成员引用的
    连接必须属于本租户，`(backend_model, backend_route_ref)` 必须在该连接的模型目录中且支持所选协议。草稿不参与请求路由，发布后生效。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（名称或模型名已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelRouteGroup]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelRouteGroupRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelRouteGroup]]:
    """ 新建路由组草稿

     租户管理员。`name` 与 `model_slug` 在租户内唯一。`members` 的顺序即优先级（`order` 策略按顺序尝试，最多 20 个）；成员引用的
    连接必须属于本租户，`(backend_model, backend_route_ref)` 必须在该连接的模型目录中且支持所选协议。草稿不参与请求路由，发布后生效。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（名称或模型名已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelRouteGroupRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelRouteGroup]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
