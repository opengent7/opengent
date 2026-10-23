from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image_scan_report import CustomImageScanReport
from ...models.error_body import ErrorBody
from ...models.get_custom_image_build_scan_layer import GetCustomImageBuildScanLayer
from ...models.get_custom_image_build_scan_severity import (
    GetCustomImageBuildScanSeverity,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    build: str,
    *,
    severity: Union[Unset, GetCustomImageBuildScanSeverity] = UNSET,
    layer: Union[Unset, GetCustomImageBuildScanLayer] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    json_severity: Union[Unset, str] = UNSET
    if not isinstance(severity, Unset):
        json_severity = severity.value

    params["severity"] = json_severity

    json_layer: Union[Unset, str] = UNSET
    if not isinstance(layer, Unset):
        json_layer = layer.value

    params["layer"] = json_layer


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/custom-image-builds/{build}/scan".format(build=build,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImageScanReport, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImageScanReport.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImageScanReport, ErrorBody]]:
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
    severity: Union[Unset, GetCustomImageBuildScanSeverity] = UNSET,
    layer: Union[Unset, GetCustomImageBuildScanLayer] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageScanReport, ErrorBody]]:
    """ 漏洞扫描报告

     构建机用 Trivy 扫描规范化后的产物（plan-custom-images.md 6.1）。每条漏洞标明所在层：`base`（Runtime 基础层，属于平台，
    只展示不阻断）或新增层（按租户策略与平台下限判定）。最多保存 3000 条（严重级别高、新增层的在前），`truncated` 表示有省略。
    `severity` 与 `layer` 只筛选返回的明细，不影响 `summary`。扫描报告只对能管理该镜像的角色可见，读取写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        severity (Union[Unset, GetCustomImageBuildScanSeverity]):
        layer (Union[Unset, GetCustomImageBuildScanLayer]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageScanReport, ErrorBody]]
     """


    kwargs = _get_kwargs(
        build=build,
severity=severity,
layer=layer,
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
    severity: Union[Unset, GetCustomImageBuildScanSeverity] = UNSET,
    layer: Union[Unset, GetCustomImageBuildScanLayer] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageScanReport, ErrorBody]]:
    """ 漏洞扫描报告

     构建机用 Trivy 扫描规范化后的产物（plan-custom-images.md 6.1）。每条漏洞标明所在层：`base`（Runtime 基础层，属于平台，
    只展示不阻断）或新增层（按租户策略与平台下限判定）。最多保存 3000 条（严重级别高、新增层的在前），`truncated` 表示有省略。
    `severity` 与 `layer` 只筛选返回的明细，不影响 `summary`。扫描报告只对能管理该镜像的角色可见，读取写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        severity (Union[Unset, GetCustomImageBuildScanSeverity]):
        layer (Union[Unset, GetCustomImageBuildScanLayer]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageScanReport, ErrorBody]
     """


    return sync_detailed(
        build=build,
client=client,
severity=severity,
layer=layer,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    build: str,
    *,
    client: Union[AuthenticatedClient, Client],
    severity: Union[Unset, GetCustomImageBuildScanSeverity] = UNSET,
    layer: Union[Unset, GetCustomImageBuildScanLayer] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageScanReport, ErrorBody]]:
    """ 漏洞扫描报告

     构建机用 Trivy 扫描规范化后的产物（plan-custom-images.md 6.1）。每条漏洞标明所在层：`base`（Runtime 基础层，属于平台，
    只展示不阻断）或新增层（按租户策略与平台下限判定）。最多保存 3000 条（严重级别高、新增层的在前），`truncated` 表示有省略。
    `severity` 与 `layer` 只筛选返回的明细，不影响 `summary`。扫描报告只对能管理该镜像的角色可见，读取写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        severity (Union[Unset, GetCustomImageBuildScanSeverity]):
        layer (Union[Unset, GetCustomImageBuildScanLayer]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageScanReport, ErrorBody]]
     """


    kwargs = _get_kwargs(
        build=build,
severity=severity,
layer=layer,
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
    severity: Union[Unset, GetCustomImageBuildScanSeverity] = UNSET,
    layer: Union[Unset, GetCustomImageBuildScanLayer] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageScanReport, ErrorBody]]:
    """ 漏洞扫描报告

     构建机用 Trivy 扫描规范化后的产物（plan-custom-images.md 6.1）。每条漏洞标明所在层：`base`（Runtime 基础层，属于平台，
    只展示不阻断）或新增层（按租户策略与平台下限判定）。最多保存 3000 条（严重级别高、新增层的在前），`truncated` 表示有省略。
    `severity` 与 `layer` 只筛选返回的明细，不影响 `summary`。扫描报告只对能管理该镜像的角色可见，读取写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        severity (Union[Unset, GetCustomImageBuildScanSeverity]):
        layer (Union[Unset, GetCustomImageBuildScanLayer]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageScanReport, ErrorBody]
     """


    return (await asyncio_detailed(
        build=build,
client=client,
severity=severity,
layer=layer,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
