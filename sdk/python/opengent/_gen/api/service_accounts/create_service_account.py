from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_service_account_request import CreateServiceAccountRequest
from ...models.error_body import ErrorBody
from ...models.service_account import ServiceAccount
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/service-accounts",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ServiceAccount]]:
    if response.status_code == 201:
        response_201 = ServiceAccount.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ServiceAccount]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ServiceAccount]]:
    """ 创建服务账号

     租户管理员，必须以登录会话调用（需求文档 §6.2）。服务账号是租户内的非人类身份，供其他系统经 SDK / API 对接：
    `role` 取 `tenant_admin`、`project_admin`、`project_member` 之一；项目角色必须给出 `project_ids`（本租户的项目），
    `tenant_admin` 不能给出项目。`scopes` 进一步限制：`read` 只能调用读取接口，`write` 可以调用全部接口。服务账号不能进入实例
    （`connectInstance` 返回 `403`），以服务账号创建实例时必须给出归属成员 `owner_id`。每个租户最多 100 个服务账号。
    创建后用 `createServiceAccountKey` 生成 API Key。
    错误码：`INVALID_ARGUMENT`、`CONFLICT`（名称重复）、`QUOTA_EXCEEDED`、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateServiceAccountRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ServiceAccount]]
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
    body: CreateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ServiceAccount]]:
    """ 创建服务账号

     租户管理员，必须以登录会话调用（需求文档 §6.2）。服务账号是租户内的非人类身份，供其他系统经 SDK / API 对接：
    `role` 取 `tenant_admin`、`project_admin`、`project_member` 之一；项目角色必须给出 `project_ids`（本租户的项目），
    `tenant_admin` 不能给出项目。`scopes` 进一步限制：`read` 只能调用读取接口，`write` 可以调用全部接口。服务账号不能进入实例
    （`connectInstance` 返回 `403`），以服务账号创建实例时必须给出归属成员 `owner_id`。每个租户最多 100 个服务账号。
    创建后用 `createServiceAccountKey` 生成 API Key。
    错误码：`INVALID_ARGUMENT`、`CONFLICT`（名称重复）、`QUOTA_EXCEEDED`、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateServiceAccountRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ServiceAccount]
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
    body: CreateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ServiceAccount]]:
    """ 创建服务账号

     租户管理员，必须以登录会话调用（需求文档 §6.2）。服务账号是租户内的非人类身份，供其他系统经 SDK / API 对接：
    `role` 取 `tenant_admin`、`project_admin`、`project_member` 之一；项目角色必须给出 `project_ids`（本租户的项目），
    `tenant_admin` 不能给出项目。`scopes` 进一步限制：`read` 只能调用读取接口，`write` 可以调用全部接口。服务账号不能进入实例
    （`connectInstance` 返回 `403`），以服务账号创建实例时必须给出归属成员 `owner_id`。每个租户最多 100 个服务账号。
    创建后用 `createServiceAccountKey` 生成 API Key。
    错误码：`INVALID_ARGUMENT`、`CONFLICT`（名称重复）、`QUOTA_EXCEEDED`、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateServiceAccountRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ServiceAccount]]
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
    body: CreateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ServiceAccount]]:
    """ 创建服务账号

     租户管理员，必须以登录会话调用（需求文档 §6.2）。服务账号是租户内的非人类身份，供其他系统经 SDK / API 对接：
    `role` 取 `tenant_admin`、`project_admin`、`project_member` 之一；项目角色必须给出 `project_ids`（本租户的项目），
    `tenant_admin` 不能给出项目。`scopes` 进一步限制：`read` 只能调用读取接口，`write` 可以调用全部接口。服务账号不能进入实例
    （`connectInstance` 返回 `403`），以服务账号创建实例时必须给出归属成员 `owner_id`。每个租户最多 100 个服务账号。
    创建后用 `createServiceAccountKey` 生成 API Key。
    错误码：`INVALID_ARGUMENT`、`CONFLICT`（名称重复）、`QUOTA_EXCEEDED`、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateServiceAccountRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ServiceAccount]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
