from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_platform_image_builds_status_item import (
    ListPlatformImageBuildsStatusItem,
)
from ...models.platform_image_build_list import PlatformImageBuildList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    status: Union[Unset, list[ListPlatformImageBuildsStatusItem]] = UNSET,
    tenant_id: Union[Unset, str] = UNSET,
    builder_target_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    json_status: Union[Unset, list[str]] = UNSET
    if not isinstance(status, Unset):
        json_status = []
        for status_item_data in status:
            status_item = status_item_data.value
            json_status.append(status_item)


    params["status"] = json_status

    params["tenant_id"] = tenant_id

    params["builder_target_id"] = builder_target_id

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/image-builds",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, PlatformImageBuildList]]:
    if response.status_code == 200:
        response_200 = PlatformImageBuildList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, PlatformImageBuildList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    status: Union[Unset, list[ListPlatformImageBuildsStatusItem]] = UNSET,
    tenant_id: Union[Unset, str] = UNSET,
    builder_target_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, PlatformImageBuildList]]:
    r""" 跨租户构建队列

     超级管理员跨租户列出自定义镜像构建（plan-custom-images.md 第九节\"跨租户构建队列\"），新的在前，游标分页。只含元数据：
    不含规范、日志、漏洞明细与失败说明正文（失败原因只有 `error_code`）。可按状态（可重复）、租户与构建机筛选。每次查询写审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        status (Union[Unset, list[ListPlatformImageBuildsStatusItem]]):
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        builder_target_id (Union[Unset, str]):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PlatformImageBuildList]]
     """


    kwargs = _get_kwargs(
        status=status,
tenant_id=tenant_id,
builder_target_id=builder_target_id,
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
    status: Union[Unset, list[ListPlatformImageBuildsStatusItem]] = UNSET,
    tenant_id: Union[Unset, str] = UNSET,
    builder_target_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, PlatformImageBuildList]]:
    r""" 跨租户构建队列

     超级管理员跨租户列出自定义镜像构建（plan-custom-images.md 第九节\"跨租户构建队列\"），新的在前，游标分页。只含元数据：
    不含规范、日志、漏洞明细与失败说明正文（失败原因只有 `error_code`）。可按状态（可重复）、租户与构建机筛选。每次查询写审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        status (Union[Unset, list[ListPlatformImageBuildsStatusItem]]):
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        builder_target_id (Union[Unset, str]):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PlatformImageBuildList]
     """


    return sync_detailed(
        client=client,
status=status,
tenant_id=tenant_id,
builder_target_id=builder_target_id,
page_size=page_size,
page_token=page_token,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    status: Union[Unset, list[ListPlatformImageBuildsStatusItem]] = UNSET,
    tenant_id: Union[Unset, str] = UNSET,
    builder_target_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, PlatformImageBuildList]]:
    r""" 跨租户构建队列

     超级管理员跨租户列出自定义镜像构建（plan-custom-images.md 第九节\"跨租户构建队列\"），新的在前，游标分页。只含元数据：
    不含规范、日志、漏洞明细与失败说明正文（失败原因只有 `error_code`）。可按状态（可重复）、租户与构建机筛选。每次查询写审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        status (Union[Unset, list[ListPlatformImageBuildsStatusItem]]):
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        builder_target_id (Union[Unset, str]):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, PlatformImageBuildList]]
     """


    kwargs = _get_kwargs(
        status=status,
tenant_id=tenant_id,
builder_target_id=builder_target_id,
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
    status: Union[Unset, list[ListPlatformImageBuildsStatusItem]] = UNSET,
    tenant_id: Union[Unset, str] = UNSET,
    builder_target_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, PlatformImageBuildList]]:
    r""" 跨租户构建队列

     超级管理员跨租户列出自定义镜像构建（plan-custom-images.md 第九节\"跨租户构建队列\"），新的在前，游标分页。只含元数据：
    不含规范、日志、漏洞明细与失败说明正文（失败原因只有 `error_code`）。可按状态（可重复）、租户与构建机筛选。每次查询写审计。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        status (Union[Unset, list[ListPlatformImageBuildsStatusItem]]):
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        builder_target_id (Union[Unset, str]):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, PlatformImageBuildList]
     """


    return (await asyncio_detailed(
        client=client,
status=status,
tenant_id=tenant_id,
builder_target_id=builder_target_id,
page_size=page_size,
page_token=page_token,

    )).parsed
