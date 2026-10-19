from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.service_account import ServiceAccount
from ...models.update_service_account_request import UpdateServiceAccountRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    service_account: str,
    *,
    body: UpdateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/service-accounts/{service_account}".format(service_account=service_account,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ServiceAccount]]:
    if response.status_code == 200:
        response_200 = ServiceAccount.from_dict(response.json())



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
    service_account: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ServiceAccount]]:
    """ 修改服务账号

     租户管理员，必须以登录会话调用。未提供的字段保持不变；`project_ids` 整体替换。修改角色、项目与 scope 对已有 Key
    立即生效。`status=disabled` 停用服务账号，其 Key 立即失效（不吊销，恢复为 `active` 后未过期的 Key 重新可用）。
    错误码：`INVALID_ARGUMENT`、`CONFLICT`、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateServiceAccountRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ServiceAccount]]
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
    body: UpdateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ServiceAccount]]:
    """ 修改服务账号

     租户管理员，必须以登录会话调用。未提供的字段保持不变；`project_ids` 整体替换。修改角色、项目与 scope 对已有 Key
    立即生效。`status=disabled` 停用服务账号，其 Key 立即失效（不吊销，恢复为 `active` 后未过期的 Key 重新可用）。
    错误码：`INVALID_ARGUMENT`、`CONFLICT`、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateServiceAccountRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ServiceAccount]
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
    body: UpdateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ServiceAccount]]:
    """ 修改服务账号

     租户管理员，必须以登录会话调用。未提供的字段保持不变；`project_ids` 整体替换。修改角色、项目与 scope 对已有 Key
    立即生效。`status=disabled` 停用服务账号，其 Key 立即失效（不吊销，恢复为 `active` 后未过期的 Key 重新可用）。
    错误码：`INVALID_ARGUMENT`、`CONFLICT`、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateServiceAccountRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ServiceAccount]]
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
    body: UpdateServiceAccountRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ServiceAccount]]:
    """ 修改服务账号

     租户管理员，必须以登录会话调用。未提供的字段保持不变；`project_ids` 整体替换。修改角色、项目与 scope 对已有 Key
    立即生效。`status=disabled` 停用服务账号，其 Key 立即失效（不吊销，恢复为 `active` 后未过期的 Key 重新可用）。
    错误码：`INVALID_ARGUMENT`、`CONFLICT`、`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        service_account (str):  Example: sa_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateServiceAccountRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ServiceAccount]
     """


    return (await asyncio_detailed(
        service_account=service_account,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
