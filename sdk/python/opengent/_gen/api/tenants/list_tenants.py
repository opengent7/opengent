from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_tenants_status import ListTenantsStatus
from ...models.tenant_list import TenantList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    q: Union[Unset, str] = UNSET,
    status: Union[Unset, ListTenantsStatus] = UNSET,
    id: Union[Unset, list[str]] = UNSET,
    include_total: Union[Unset, bool] = False,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["q"] = q

    json_status: Union[Unset, str] = UNSET
    if not isinstance(status, Unset):
        json_status = status.value

    params["status"] = json_status

    json_id: Union[Unset, list[str]] = UNSET
    if not isinstance(id, Unset):
        json_id = id


    params["id"] = json_id

    params["include_total"] = include_total

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/tenants",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantList]]:
    if response.status_code == 200:
        response_200 = TenantList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, TenantList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    q: Union[Unset, str] = UNSET,
    status: Union[Unset, ListTenantsStatus] = UNSET,
    id: Union[Unset, list[str]] = UNSET,
    include_total: Union[Unset, bool] = False,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TenantList]]:
    """ 租户列表

     超级管理员，跨租户；`q` 按名称或 slug 搜索；`status` 按状态筛选；`id`（可重复）只返回这些租户，用于把列表中的租户 ID
    显示为名称，不需要拉取全部租户；`include_total=true` 时另外返回符合筛选条件的总数 `total`。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        q (Union[Unset, str]):  Example: acme.
        status (Union[Unset, ListTenantsStatus]):
        id (Union[Unset, list[str]]):
        include_total (Union[Unset, bool]):  Default: False.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantList]]
     """


    kwargs = _get_kwargs(
        q=q,
status=status,
id=id,
include_total=include_total,
page_size=page_size,
page_token=page_token,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    q: Union[Unset, str] = UNSET,
    status: Union[Unset, ListTenantsStatus] = UNSET,
    id: Union[Unset, list[str]] = UNSET,
    include_total: Union[Unset, bool] = False,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TenantList]]:
    """ 租户列表

     超级管理员，跨租户；`q` 按名称或 slug 搜索；`status` 按状态筛选；`id`（可重复）只返回这些租户，用于把列表中的租户 ID
    显示为名称，不需要拉取全部租户；`include_total=true` 时另外返回符合筛选条件的总数 `total`。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        q (Union[Unset, str]):  Example: acme.
        status (Union[Unset, ListTenantsStatus]):
        id (Union[Unset, list[str]]):
        include_total (Union[Unset, bool]):  Default: False.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantList]
     """


    return sync_detailed(
        client=client,
q=q,
status=status,
id=id,
include_total=include_total,
page_size=page_size,
page_token=page_token,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    q: Union[Unset, str] = UNSET,
    status: Union[Unset, ListTenantsStatus] = UNSET,
    id: Union[Unset, list[str]] = UNSET,
    include_total: Union[Unset, bool] = False,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TenantList]]:
    """ 租户列表

     超级管理员，跨租户；`q` 按名称或 slug 搜索；`status` 按状态筛选；`id`（可重复）只返回这些租户，用于把列表中的租户 ID
    显示为名称，不需要拉取全部租户；`include_total=true` 时另外返回符合筛选条件的总数 `total`。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        q (Union[Unset, str]):  Example: acme.
        status (Union[Unset, ListTenantsStatus]):
        id (Union[Unset, list[str]]):
        include_total (Union[Unset, bool]):  Default: False.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantList]]
     """


    kwargs = _get_kwargs(
        q=q,
status=status,
id=id,
include_total=include_total,
page_size=page_size,
page_token=page_token,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    q: Union[Unset, str] = UNSET,
    status: Union[Unset, ListTenantsStatus] = UNSET,
    id: Union[Unset, list[str]] = UNSET,
    include_total: Union[Unset, bool] = False,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TenantList]]:
    """ 租户列表

     超级管理员，跨租户；`q` 按名称或 slug 搜索；`status` 按状态筛选；`id`（可重复）只返回这些租户，用于把列表中的租户 ID
    显示为名称，不需要拉取全部租户；`include_total=true` 时另外返回符合筛选条件的总数 `total`。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        q (Union[Unset, str]):  Example: acme.
        status (Union[Unset, ListTenantsStatus]):
        id (Union[Unset, list[str]]):
        include_total (Union[Unset, bool]):  Default: False.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantList]
     """


    return (await asyncio_detailed(
        client=client,
q=q,
status=status,
id=id,
include_total=include_total,
page_size=page_size,
page_token=page_token,

    )).parsed
