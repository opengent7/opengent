from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant_member import TenantMember
from ...models.update_member_request import UpdateMemberRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    user: str,
    *,
    body: UpdateMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/tenants/{tenant}/members/{user}".format(tenant=tenant,user=user,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantMember]]:
    if response.status_code == 200:
        response_200 = TenantMember.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, TenantMember]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    tenant: str,
    user: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TenantMember]]:
    """ 修改成员角色或状态

     租户管理员。租户必须始终保留至少一个有效的租户管理员。停用的成员无法进入该租户，不影响其在其他租户中的身份。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`（最后一个租户管理员）。

    Args:
        tenant (str):  Example: acme.
        user (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateMemberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantMember]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
user=user,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    user: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TenantMember]]:
    """ 修改成员角色或状态

     租户管理员。租户必须始终保留至少一个有效的租户管理员。停用的成员无法进入该租户，不影响其在其他租户中的身份。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`（最后一个租户管理员）。

    Args:
        tenant (str):  Example: acme.
        user (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateMemberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantMember]
     """


    return sync_detailed(
        tenant=tenant,
user=user,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    user: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TenantMember]]:
    """ 修改成员角色或状态

     租户管理员。租户必须始终保留至少一个有效的租户管理员。停用的成员无法进入该租户，不影响其在其他租户中的身份。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`（最后一个租户管理员）。

    Args:
        tenant (str):  Example: acme.
        user (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateMemberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantMember]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
user=user,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    user: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMemberRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TenantMember]]:
    """ 修改成员角色或状态

     租户管理员。租户必须始终保留至少一个有效的租户管理员。停用的成员无法进入该租户，不影响其在其他租户中的身份。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`（最后一个租户管理员）。

    Args:
        tenant (str):  Example: acme.
        user (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpdateMemberRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantMember]
     """


    return (await asyncio_detailed(
        tenant=tenant,
user=user,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
