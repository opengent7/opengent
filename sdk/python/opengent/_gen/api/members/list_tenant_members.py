from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant_member_list import TenantMemberList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    *,
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["q"] = q

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/tenants/{tenant}/members".format(tenant=tenant,),
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantMemberList]]:
    if response.status_code == 200:
        response_200 = TenantMemberList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, TenantMemberList]]:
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
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TenantMemberList]]:
    """ 租户成员列表

     所有租户角色都可以查看（项目管理员需要从中挑选项目成员）；`q` 按邮箱或姓名搜索。
    错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        q (Union[Unset, str]):  Example: acme.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantMemberList]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
q=q,
page_size=page_size,
page_token=page_token,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TenantMemberList]]:
    """ 租户成员列表

     所有租户角色都可以查看（项目管理员需要从中挑选项目成员）；`q` 按邮箱或姓名搜索。
    错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        q (Union[Unset, str]):  Example: acme.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantMemberList]
     """


    return sync_detailed(
        tenant=tenant,
client=client,
q=q,
page_size=page_size,
page_token=page_token,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TenantMemberList]]:
    """ 租户成员列表

     所有租户角色都可以查看（项目管理员需要从中挑选项目成员）；`q` 按邮箱或姓名搜索。
    错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        q (Union[Unset, str]):  Example: acme.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantMemberList]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
q=q,
page_size=page_size,
page_token=page_token,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TenantMemberList]]:
    """ 租户成员列表

     所有租户角色都可以查看（项目管理员需要从中挑选项目成员）；`q` 按邮箱或姓名搜索。
    错误码：`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        q (Union[Unset, str]):  Example: acme.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantMemberList]
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,
q=q,
page_size=page_size,
page_token=page_token,

    )).parsed
