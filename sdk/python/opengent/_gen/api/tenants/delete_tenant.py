from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.delete_tenant_request import DeleteTenantRequest
from ...models.error_body import ErrorBody
from ...models.tenant import Tenant
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    *,
    body: DeleteTenantRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/tenants/{tenant}:delete".format(tenant=tenant,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Tenant]]:
    if response.status_code == 200:
        response_200 = Tenant.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Tenant]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: DeleteTenantRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Tenant]]:
    """ 删除租户

     租户管理员或超级管理员（需求文档 §6.8.2，P1）。租户进入删除宽限期（固定 30 天，状态 `deleting`）：全部实例停止，普通成员
    不能再进入该租户，租户管理员仍可登录并撤销删除；租户管理员收到通知。宽限期内租户管理员与超级管理员可以 `:restore`。到期后清除实例、快照、对象存储中的数据与全部租户
    记录，审计日志保留。必须以登录会话调用，并在 `confirm_slug` 中输入租户的 slug。删除前请先导出需要的数据。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（slug 不一致）、`INVALID_STATE`（已在删除中）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (DeleteTenantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Tenant]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: DeleteTenantRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Tenant]]:
    """ 删除租户

     租户管理员或超级管理员（需求文档 §6.8.2，P1）。租户进入删除宽限期（固定 30 天，状态 `deleting`）：全部实例停止，普通成员
    不能再进入该租户，租户管理员仍可登录并撤销删除；租户管理员收到通知。宽限期内租户管理员与超级管理员可以 `:restore`。到期后清除实例、快照、对象存储中的数据与全部租户
    记录，审计日志保留。必须以登录会话调用，并在 `confirm_slug` 中输入租户的 slug。删除前请先导出需要的数据。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（slug 不一致）、`INVALID_STATE`（已在删除中）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (DeleteTenantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Tenant]
     """


    return sync_detailed(
        tenant=tenant,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: DeleteTenantRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Tenant]]:
    """ 删除租户

     租户管理员或超级管理员（需求文档 §6.8.2，P1）。租户进入删除宽限期（固定 30 天，状态 `deleting`）：全部实例停止，普通成员
    不能再进入该租户，租户管理员仍可登录并撤销删除；租户管理员收到通知。宽限期内租户管理员与超级管理员可以 `:restore`。到期后清除实例、快照、对象存储中的数据与全部租户
    记录，审计日志保留。必须以登录会话调用，并在 `confirm_slug` 中输入租户的 slug。删除前请先导出需要的数据。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（slug 不一致）、`INVALID_STATE`（已在删除中）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (DeleteTenantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Tenant]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: DeleteTenantRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Tenant]]:
    """ 删除租户

     租户管理员或超级管理员（需求文档 §6.8.2，P1）。租户进入删除宽限期（固定 30 天，状态 `deleting`）：全部实例停止，普通成员
    不能再进入该租户，租户管理员仍可登录并撤销删除；租户管理员收到通知。宽限期内租户管理员与超级管理员可以 `:restore`。到期后清除实例、快照、对象存储中的数据与全部租户
    记录，审计日志保留。必须以登录会话调用，并在 `confirm_slug` 中输入租户的 slug。删除前请先导出需要的数据。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（slug 不一致）、`INVALID_STATE`（已在删除中）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (DeleteTenantRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Tenant]
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
