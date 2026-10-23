from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image_build_log_page import CustomImageBuildLogPage
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    build: str,
    *,
    after_seq: Union[Unset, int] = -1,
    limit: Union[Unset, int] = 64,
    follow: Union[Unset, bool] = False,
    last_event_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(last_event_id, Unset):
        headers["Last-Event-ID"] = last_event_id

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["after_seq"] = after_seq

    params["limit"] = limit

    params["follow"] = follow


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/custom-image-builds/{build}/logs".format(build=build,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImageBuildLogPage, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImageBuildLogPage.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImageBuildLogPage, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    build: str,
    *,
    client: Union[AuthenticatedClient, Client],
    after_seq: Union[Unset, int] = -1,
    limit: Union[Unset, int] = 64,
    follow: Union[Unset, bool] = False,
    last_event_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageBuildLogPage, ErrorBody]]:
    """ 构建日志

     构建日志按 `seq` 递增的分块保存（每块 ≤ 64 KiB，每次构建最多 `log_mib`，超出截断并标记 `truncated`），保留 30 天
    （平台设置 `log_retention_days`）。默认返回 JSON 分页：`after_seq` 之后的至多 `limit` 个分块，`next_seq` 作为下一页的
    `after_seq`；`complete` 表示构建已结束且没有更多日志。`follow=true` 时返回 SSE：每个分块一个 `log` 事件（`id` 为
    `seq`，可用 `Last-Event-ID` 续传），构建结束且日志读完后发送一个 `end` 事件并关闭；空闲时每 15 秒一行注释心跳。
    日志属于租户数据，只对能管理该镜像的角色可见，读取写审计。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        after_seq (Union[Unset, int]):  Default: -1. Example: -1.
        limit (Union[Unset, int]):  Default: 64.
        follow (Union[Unset, bool]):  Default: False.
        last_event_id (Union[Unset, str]):  Example: 12.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageBuildLogPage, ErrorBody]]
     """


    kwargs = _get_kwargs(
        build=build,
after_seq=after_seq,
limit=limit,
follow=follow,
last_event_id=last_event_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    build: str,
    *,
    client: Union[AuthenticatedClient, Client],
    after_seq: Union[Unset, int] = -1,
    limit: Union[Unset, int] = 64,
    follow: Union[Unset, bool] = False,
    last_event_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageBuildLogPage, ErrorBody]]:
    """ 构建日志

     构建日志按 `seq` 递增的分块保存（每块 ≤ 64 KiB，每次构建最多 `log_mib`，超出截断并标记 `truncated`），保留 30 天
    （平台设置 `log_retention_days`）。默认返回 JSON 分页：`after_seq` 之后的至多 `limit` 个分块，`next_seq` 作为下一页的
    `after_seq`；`complete` 表示构建已结束且没有更多日志。`follow=true` 时返回 SSE：每个分块一个 `log` 事件（`id` 为
    `seq`，可用 `Last-Event-ID` 续传），构建结束且日志读完后发送一个 `end` 事件并关闭；空闲时每 15 秒一行注释心跳。
    日志属于租户数据，只对能管理该镜像的角色可见，读取写审计。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        after_seq (Union[Unset, int]):  Default: -1. Example: -1.
        limit (Union[Unset, int]):  Default: 64.
        follow (Union[Unset, bool]):  Default: False.
        last_event_id (Union[Unset, str]):  Example: 12.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageBuildLogPage, ErrorBody]
     """


    return sync_detailed(
        build=build,
client=client,
after_seq=after_seq,
limit=limit,
follow=follow,
last_event_id=last_event_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    build: str,
    *,
    client: Union[AuthenticatedClient, Client],
    after_seq: Union[Unset, int] = -1,
    limit: Union[Unset, int] = 64,
    follow: Union[Unset, bool] = False,
    last_event_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageBuildLogPage, ErrorBody]]:
    """ 构建日志

     构建日志按 `seq` 递增的分块保存（每块 ≤ 64 KiB，每次构建最多 `log_mib`，超出截断并标记 `truncated`），保留 30 天
    （平台设置 `log_retention_days`）。默认返回 JSON 分页：`after_seq` 之后的至多 `limit` 个分块，`next_seq` 作为下一页的
    `after_seq`；`complete` 表示构建已结束且没有更多日志。`follow=true` 时返回 SSE：每个分块一个 `log` 事件（`id` 为
    `seq`，可用 `Last-Event-ID` 续传），构建结束且日志读完后发送一个 `end` 事件并关闭；空闲时每 15 秒一行注释心跳。
    日志属于租户数据，只对能管理该镜像的角色可见，读取写审计。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        after_seq (Union[Unset, int]):  Default: -1. Example: -1.
        limit (Union[Unset, int]):  Default: 64.
        follow (Union[Unset, bool]):  Default: False.
        last_event_id (Union[Unset, str]):  Example: 12.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageBuildLogPage, ErrorBody]]
     """


    kwargs = _get_kwargs(
        build=build,
after_seq=after_seq,
limit=limit,
follow=follow,
last_event_id=last_event_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    build: str,
    *,
    client: Union[AuthenticatedClient, Client],
    after_seq: Union[Unset, int] = -1,
    limit: Union[Unset, int] = 64,
    follow: Union[Unset, bool] = False,
    last_event_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageBuildLogPage, ErrorBody]]:
    """ 构建日志

     构建日志按 `seq` 递增的分块保存（每块 ≤ 64 KiB，每次构建最多 `log_mib`，超出截断并标记 `truncated`），保留 30 天
    （平台设置 `log_retention_days`）。默认返回 JSON 分页：`after_seq` 之后的至多 `limit` 个分块，`next_seq` 作为下一页的
    `after_seq`；`complete` 表示构建已结束且没有更多日志。`follow=true` 时返回 SSE：每个分块一个 `log` 事件（`id` 为
    `seq`，可用 `Last-Event-ID` 续传），构建结束且日志读完后发送一个 `end` 事件并关闭；空闲时每 15 秒一行注释心跳。
    日志属于租户数据，只对能管理该镜像的角色可见，读取写审计。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        after_seq (Union[Unset, int]):  Default: -1. Example: -1.
        limit (Union[Unset, int]):  Default: 64.
        follow (Union[Unset, bool]):  Default: False.
        last_event_id (Union[Unset, str]):  Example: 12.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageBuildLogPage, ErrorBody]
     """


    return (await asyncio_detailed(
        build=build,
client=client,
after_seq=after_seq,
limit=limit,
follow=follow,
last_event_id=last_event_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
