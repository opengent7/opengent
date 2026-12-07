from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_model_gateway_policy_request import (
    CreateModelGatewayPolicyRequest,
)
from ...models.error_body import ErrorBody
from ...models.model_gateway_policy import ModelGatewayPolicy
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateModelGatewayPolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/policies",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ModelGatewayPolicy]]:
    if response.status_code == 201:
        response_201 = ModelGatewayPolicy.from_dict(response.json())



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

    if response.status_code == 422:
        response_422 = ErrorBody.from_dict(response.json())



        return response_422

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ModelGatewayPolicy]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateModelGatewayPolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayPolicy]]:
    """ 创建模型网关声明式策略规则

     租户管理员（D-127）。创建一条纯声明式、无任意代码、无正则（免疫 ReDoS）的租户级模型网关护栏或路由偏好策略规则。
    每租户上限 100 条；引用的项目、路由组与连接必须属于当前租户。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（名称重复）、`QUOTA_EXCEEDED`（超出每租户上限）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelGatewayPolicyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPolicy]]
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
    body: CreateModelGatewayPolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayPolicy]]:
    """ 创建模型网关声明式策略规则

     租户管理员（D-127）。创建一条纯声明式、无任意代码、无正则（免疫 ReDoS）的租户级模型网关护栏或路由偏好策略规则。
    每租户上限 100 条；引用的项目、路由组与连接必须属于当前租户。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（名称重复）、`QUOTA_EXCEEDED`（超出每租户上限）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelGatewayPolicyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPolicy]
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
    body: CreateModelGatewayPolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ModelGatewayPolicy]]:
    """ 创建模型网关声明式策略规则

     租户管理员（D-127）。创建一条纯声明式、无任意代码、无正则（免疫 ReDoS）的租户级模型网关护栏或路由偏好策略规则。
    每租户上限 100 条；引用的项目、路由组与连接必须属于当前租户。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（名称重复）、`QUOTA_EXCEEDED`（超出每租户上限）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelGatewayPolicyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ModelGatewayPolicy]]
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
    body: CreateModelGatewayPolicyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ModelGatewayPolicy]]:
    """ 创建模型网关声明式策略规则

     租户管理员（D-127）。创建一条纯声明式、无任意代码、无正则（免疫 ReDoS）的租户级模型网关护栏或路由偏好策略规则。
    每租户上限 100 条；引用的项目、路由组与连接必须属于当前租户。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（名称重复）、`QUOTA_EXCEEDED`（超出每租户上限）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateModelGatewayPolicyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ModelGatewayPolicy]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
