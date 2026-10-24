import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.export_usage_report_group_by import ExportUsageReportGroupBy
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    group_by: ExportUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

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
        "url": "/usage/report/export",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, str]]:
    if response.status_code == 200:
        response_200 = response.text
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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, str]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    group_by: ExportUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, str]]:
    """ 导出用量报表（CSV）

     与 `getUsageReport` 相同的参数与权限，返回 UTF-8 CSV（第一行是表头，指标单位与 JSON 相同）。导出写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        group_by (ExportUsageReportGroupBy): `target_scope`：按机器归属分组，`tenant` 为租户自有机器，`platform`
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
        Response[Union[ErrorBody, str]]
     """


    kwargs = _get_kwargs(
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
    group_by: ExportUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, str]]:
    """ 导出用量报表（CSV）

     与 `getUsageReport` 相同的参数与权限，返回 UTF-8 CSV（第一行是表头，指标单位与 JSON 相同）。导出写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        group_by (ExportUsageReportGroupBy): `target_scope`：按机器归属分组，`tenant` 为租户自有机器，`platform`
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
        Union[ErrorBody, str]
     """


    return sync_detailed(
        client=client,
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
    group_by: ExportUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, str]]:
    """ 导出用量报表（CSV）

     与 `getUsageReport` 相同的参数与权限，返回 UTF-8 CSV（第一行是表头，指标单位与 JSON 相同）。导出写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        group_by (ExportUsageReportGroupBy): `target_scope`：按机器归属分组，`tenant` 为租户自有机器，`platform`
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
        Response[Union[ErrorBody, str]]
     """


    kwargs = _get_kwargs(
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
    group_by: ExportUsageReportGroupBy,
    from_: Union[Unset, datetime.date] = UNSET,
    to: Union[Unset, datetime.date] = UNSET,
    tz: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, str]]:
    """ 导出用量报表（CSV）

     与 `getUsageReport` 相同的参数与权限，返回 UTF-8 CSV（第一行是表头，指标单位与 JSON 相同）。导出写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（项目）、`INVALID_ARGUMENT`。

    Args:
        group_by (ExportUsageReportGroupBy): `target_scope`：按机器归属分组，`tenant` 为租户自有机器，`platform`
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
        Union[ErrorBody, str]
     """


    return (await asyncio_detailed(
        client=client,
group_by=group_by,
from_=from_,
to=to,
tz=tz,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
