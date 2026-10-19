from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant_domain import TenantDomain
from ...types import UNSET, Response, Unset


def _get_kwargs(
    id: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/tenant-domains/{id}:verify".format(id=id,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantDomain]]:
    if response.status_code == 200:
        response_200 = TenantDomain.from_dict(response.json())



        return response_200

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, TenantDomain]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, TenantDomain]]:
    """ 通过 DNS TXT 验证邮箱域名

     租户管理员。查询 _opengent-verification.<domain>，TXT 必须精确匹配 opengent-verification=<token>。
    失败为 INVALID_STATE，details 包含 expected_name、expected_value；其他租户已验证为 CONFLICT。
    错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`CONFLICT`。

    Args:
        id (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantDomain]]
     """


    kwargs = _get_kwargs(
        id=id,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, TenantDomain]]:
    """ 通过 DNS TXT 验证邮箱域名

     租户管理员。查询 _opengent-verification.<domain>，TXT 必须精确匹配 opengent-verification=<token>。
    失败为 INVALID_STATE，details 包含 expected_name、expected_value；其他租户已验证为 CONFLICT。
    错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`CONFLICT`。

    Args:
        id (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantDomain]
     """


    return sync_detailed(
        id=id,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, TenantDomain]]:
    """ 通过 DNS TXT 验证邮箱域名

     租户管理员。查询 _opengent-verification.<domain>，TXT 必须精确匹配 opengent-verification=<token>。
    失败为 INVALID_STATE，details 包含 expected_name、expected_value；其他租户已验证为 CONFLICT。
    错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`CONFLICT`。

    Args:
        id (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantDomain]]
     """


    kwargs = _get_kwargs(
        id=id,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    id: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, TenantDomain]]:
    """ 通过 DNS TXT 验证邮箱域名

     租户管理员。查询 _opengent-verification.<domain>，TXT 必须精确匹配 opengent-verification=<token>。
    失败为 INVALID_STATE，details 包含 expected_name、expected_value；其他租户已验证为 CONFLICT。
    错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_STATE`、`CONFLICT`。

    Args:
        id (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantDomain]
     """


    return (await asyncio_detailed(
        id=id,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
