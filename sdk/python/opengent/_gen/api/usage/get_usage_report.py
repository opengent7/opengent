import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.get_usage_report_group_by import GetUsageReportGroupBy
from ...models.usage_report import UsageReport
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    group_by: GetUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token

    json_group_by = group_by.value
    params["group_by"] = json_group_by

    json_from_: Union[Unset, str] = UNSET
    if not isinstance(from_, Unset):
        json_from_ = from_.isoformat()
    params["from"] = json_from_

    json_to: Union[Unset, str] = UNSET
    if not isinstance(to, Unset):
        json_to = to.isoformat()
    params["to"] = json_to

    params["tz"] = tz

    params["project_id"] = project_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/usage/report",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, UsageReport]]:
    if response.status_code == 200:
        response_200 = UsageReport.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, UsageReport]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    group_by: GetUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, UsageReport]]:
    """ 用量报表

     按项目、成员（实例所有者）、实例、执行目标或实例规格汇总一段日期内的用量（需求文档 §6.9、§10.2，P1）。数据来自按小时汇总的
    用量记录，最近一小时可能尚未汇总。租户管理员看全部；项目管理员只看所管理的项目。按运行时长降序。结果使用
    `page_size` / `page_token` / `next_page_token` 游标分页，`totals` 按筛选范围全量计算。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        group_by (GetUsageReportGroupBy): `target_scope`：按机器归属分组，`tenant` 为租户自有机器，`platform`
            为平台资源池。`custom_image`：只统计
            `image_build_seconds` 与 `image_storage_gib_hours`，按自定义镜像分组（键为镜像 ID，构建已删除时为构建 ID；标签为镜像名称），
            其他指标为 0；租户公用镜像没有项目，项目管理员看不到（D-084 第 90 项）。
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, UsageReport]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    group_by: GetUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, UsageReport]]:
    """ 用量报表

     按项目、成员（实例所有者）、实例、执行目标或实例规格汇总一段日期内的用量（需求文档 §6.9、§10.2，P1）。数据来自按小时汇总的
    用量记录，最近一小时可能尚未汇总。租户管理员看全部；项目管理员只看所管理的项目。按运行时长降序。结果使用
    `page_size` / `page_token` / `next_page_token` 游标分页，`totals` 按筛选范围全量计算。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        group_by (GetUsageReportGroupBy): `target_scope`：按机器归属分组，`tenant` 为租户自有机器，`platform`
            为平台资源池。`custom_image`：只统计
            `image_build_seconds` 与 `image_storage_gib_hours`，按自定义镜像分组（键为镜像 ID，构建已删除时为构建 ID；标签为镜像名称），
            其他指标为 0；租户公用镜像没有项目，项目管理员看不到（D-084 第 90 项）。
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, UsageReport]
     """


    return sync_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    group_by: GetUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, UsageReport]]:
    """ 用量报表

     按项目、成员（实例所有者）、实例、执行目标或实例规格汇总一段日期内的用量（需求文档 §6.9、§10.2，P1）。数据来自按小时汇总的
    用量记录，最近一小时可能尚未汇总。租户管理员看全部；项目管理员只看所管理的项目。按运行时长降序。结果使用
    `page_size` / `page_token` / `next_page_token` 游标分页，`totals` 按筛选范围全量计算。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        group_by (GetUsageReportGroupBy): `target_scope`：按机器归属分组，`tenant` 为租户自有机器，`platform`
            为平台资源池。`custom_image`：只统计
            `image_build_seconds` 与 `image_storage_gib_hours`，按自定义镜像分组（键为镜像 ID，构建已删除时为构建 ID；标签为镜像名称），
            其他指标为 0；租户公用镜像没有项目，项目管理员看不到（D-084 第 90 项）。
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, UsageReport]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    group_by: GetUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, UsageReport]]:
    """ 用量报表

     按项目、成员（实例所有者）、实例、执行目标或实例规格汇总一段日期内的用量（需求文档 §6.9、§10.2，P1）。数据来自按小时汇总的
    用量记录，最近一小时可能尚未汇总。租户管理员看全部；项目管理员只看所管理的项目。按运行时长降序。结果使用
    `page_size` / `page_token` / `next_page_token` 游标分页，`totals` 按筛选范围全量计算。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        group_by (GetUsageReportGroupBy): `target_scope`：按机器归属分组，`tenant` 为租户自有机器，`platform`
            为平台资源池。`custom_image`：只统计
            `image_build_seconds` 与 `image_storage_gib_hours`，按自定义镜像分组（键为镜像 ID，构建已删除时为构建 ID；标签为镜像名称），
            其他指标为 0；租户公用镜像没有项目，项目管理员看不到（D-084 第 90 项）。
        from_ (Union[Unset, datetime.date]):
        to (Union[Unset, datetime.date]):
        tz (Union[Unset, str]):  Example: Asia/Shanghai.
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, UsageReport]
     """


    return (await asyncio_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
