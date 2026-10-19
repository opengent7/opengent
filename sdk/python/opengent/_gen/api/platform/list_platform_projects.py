from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.platform_project_list import PlatformProjectList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    tenant_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["tenant_id"] = tenant_id

    params["q"] = q

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/projects",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, PlatformProjectList]]:
    if response.status_code == 200:
        response_200 = PlatformProjectList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, PlatformProjectList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    tenant_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, PlatformProjectList]]:
    """ 全部项目

     超级管理员跨租户列出项目，可按租户筛选、按名称或 slug 搜索（不区分大小写的包含匹配）。每次查询写审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PlatformProjectList]]
     """


    kwargs = _get_kwargs(
        tenant_id=tenant_id,
q=q,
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
    tenant_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, PlatformProjectList]]:
    """ 全部项目

     超级管理员跨租户列出项目，可按租户筛选、按名称或 slug 搜索（不区分大小写的包含匹配）。每次查询写审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PlatformProjectList]
     """


    return sync_detailed(
        client=client,
tenant_id=tenant_id,
q=q,
page_size=page_size,
page_token=page_token,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    tenant_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, PlatformProjectList]]:
    """ 全部项目

     超级管理员跨租户列出项目，可按租户筛选、按名称或 slug 搜索（不区分大小写的包含匹配）。每次查询写审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PlatformProjectList]]
     """


    kwargs = _get_kwargs(
        tenant_id=tenant_id,
q=q,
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
    tenant_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, PlatformProjectList]]:
    """ 全部项目

     超级管理员跨租户列出项目，可按租户筛选、按名称或 slug 搜索（不区分大小写的包含匹配）。每次查询写审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PlatformProjectList]
     """


    return (await asyncio_detailed(
        client=client,
tenant_id=tenant_id,
q=q,
page_size=page_size,
page_token=page_token,

    )).parsed
