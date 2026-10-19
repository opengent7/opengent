from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_service_account_key_request import CreateServiceAccountKeyRequest
from ...models.created_api_token import CreatedApiToken
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    service_account: str,
    *,
    body: CreateServiceAccountKeyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/service-accounts/{service_account}/keys".format(service_account=service_account,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CreatedApiToken, ErrorBody]]:
    if response.status_code == 201:
        response_201 = CreatedApiToken.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CreatedApiToken, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateServiceAccountKeyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CreatedApiToken, ErrorBody]]:
    """ 生成或轮换 API Key

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    租户管理员，必须以登录会话调用。Key 形如 `ogsa_...`，以 `Authorization: Bearer` 使用，权限即服务账号的角色、项目与 scope。
    必须设置过期时间（1–365 天）。给出 `rotate_from` 时为轮换：旧 Key 在 `overlap_hours`（0–168，默认 24）后失效，期间新旧
    Key 并存。每个服务账号最多 10 个有效 Key。
    错误码：`INVALID_ARGUMENT`、`QUOTA_EXCEEDED`、`INVALID_STATE`（服务账号已停用）、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateServiceAccountKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreatedApiToken, ErrorBody]]
     """


    kwargs = _get_kwargs(
        service_account=service_account,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateServiceAccountKeyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CreatedApiToken, ErrorBody]]:
    """ 生成或轮换 API Key

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    租户管理员，必须以登录会话调用。Key 形如 `ogsa_...`，以 `Authorization: Bearer` 使用，权限即服务账号的角色、项目与 scope。
    必须设置过期时间（1–365 天）。给出 `rotate_from` 时为轮换：旧 Key 在 `overlap_hours`（0–168，默认 24）后失效，期间新旧
    Key 并存。每个服务账号最多 10 个有效 Key。
    错误码：`INVALID_ARGUMENT`、`QUOTA_EXCEEDED`、`INVALID_STATE`（服务账号已停用）、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateServiceAccountKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreatedApiToken, ErrorBody]
     """


    return sync_detailed(
        service_account=service_account,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateServiceAccountKeyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CreatedApiToken, ErrorBody]]:
    """ 生成或轮换 API Key

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    租户管理员，必须以登录会话调用。Key 形如 `ogsa_...`，以 `Authorization: Bearer` 使用，权限即服务账号的角色、项目与 scope。
    必须设置过期时间（1–365 天）。给出 `rotate_from` 时为轮换：旧 Key 在 `overlap_hours`（0–168，默认 24）后失效，期间新旧
    Key 并存。每个服务账号最多 10 个有效 Key。
    错误码：`INVALID_ARGUMENT`、`QUOTA_EXCEEDED`、`INVALID_STATE`（服务账号已停用）、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateServiceAccountKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CreatedApiToken, ErrorBody]]
     """


    kwargs = _get_kwargs(
        service_account=service_account,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateServiceAccountKeyRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CreatedApiToken, ErrorBody]]:
    """ 生成或轮换 API Key

     本接口返回仅展示一次的凭据，不缓存或重放响应；传入 `Idempotency-Key` 也会重新执行请求。
    租户管理员，必须以登录会话调用。Key 形如 `ogsa_...`，以 `Authorization: Bearer` 使用，权限即服务账号的角色、项目与 scope。
    必须设置过期时间（1–365 天）。给出 `rotate_from` 时为轮换：旧 Key 在 `overlap_hours`（0–168，默认 24）后失效，期间新旧
    Key 并存。每个服务账号最多 10 个有效 Key。
    错误码：`INVALID_ARGUMENT`、`QUOTA_EXCEEDED`、`INVALID_STATE`（服务账号已停用）、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateServiceAccountKeyRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CreatedApiToken, ErrorBody]
     """


    return (await asyncio_detailed(
        service_account=service_account,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
