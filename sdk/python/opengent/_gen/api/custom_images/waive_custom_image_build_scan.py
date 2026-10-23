from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image_build import CustomImageBuild
from ...models.error_body import ErrorBody
from ...models.waive_custom_image_build_scan_request import (
    WaiveCustomImageBuildScanRequest,
)
from ...types import UNSET, Response, Unset


def _get_kwargs(
    build: str,
    *,
    body: WaiveCustomImageBuildScanRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/custom-image-builds/{build}:waive-scan".format(build=build,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImageBuild, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImageBuild.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImageBuild, ErrorBody]]:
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
    body: WaiveCustomImageBuildScanRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageBuild, ErrorBody]]:
    """ 豁免扫描阻断

     租户管理员对被扫描策略拒绝（`status = rejected`、`scan_status = blocked`）的构建豁免，必须填写原因；豁免只对这一个构建有效，
    写审计。豁免后构建继续进入在线验证（需要时）或直接成功。扫描失败（漏洞库不可用等）不能豁免，请重新扫描。租户策略或平台下限
    禁止豁免时返回 `PERMISSION_DENIED`（`details.reason = waiver_disabled`）；构建不在可豁免状态时返回 `INVALID_STATE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (WaiveCustomImageBuildScanRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageBuild, ErrorBody]]
     """


    kwargs = _get_kwargs(
        build=build,
body=body,
idempotency_key=idempotency_key,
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
    body: WaiveCustomImageBuildScanRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageBuild, ErrorBody]]:
    """ 豁免扫描阻断

     租户管理员对被扫描策略拒绝（`status = rejected`、`scan_status = blocked`）的构建豁免，必须填写原因；豁免只对这一个构建有效，
    写审计。豁免后构建继续进入在线验证（需要时）或直接成功。扫描失败（漏洞库不可用等）不能豁免，请重新扫描。租户策略或平台下限
    禁止豁免时返回 `PERMISSION_DENIED`（`details.reason = waiver_disabled`）；构建不在可豁免状态时返回 `INVALID_STATE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (WaiveCustomImageBuildScanRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageBuild, ErrorBody]
     """


    return sync_detailed(
        build=build,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    build: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: WaiveCustomImageBuildScanRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageBuild, ErrorBody]]:
    """ 豁免扫描阻断

     租户管理员对被扫描策略拒绝（`status = rejected`、`scan_status = blocked`）的构建豁免，必须填写原因；豁免只对这一个构建有效，
    写审计。豁免后构建继续进入在线验证（需要时）或直接成功。扫描失败（漏洞库不可用等）不能豁免，请重新扫描。租户策略或平台下限
    禁止豁免时返回 `PERMISSION_DENIED`（`details.reason = waiver_disabled`）；构建不在可豁免状态时返回 `INVALID_STATE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (WaiveCustomImageBuildScanRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageBuild, ErrorBody]]
     """


    kwargs = _get_kwargs(
        build=build,
body=body,
idempotency_key=idempotency_key,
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
    body: WaiveCustomImageBuildScanRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageBuild, ErrorBody]]:
    """ 豁免扫描阻断

     租户管理员对被扫描策略拒绝（`status = rejected`、`scan_status = blocked`）的构建豁免，必须填写原因；豁免只对这一个构建有效，
    写审计。豁免后构建继续进入在线验证（需要时）或直接成功。扫描失败（漏洞库不可用等）不能豁免，请重新扫描。租户策略或平台下限
    禁止豁免时返回 `PERMISSION_DENIED`（`details.reason = waiver_disabled`）；构建不在可豁免状态时返回 `INVALID_STATE`。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        build (str):  Example: cib_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (WaiveCustomImageBuildScanRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageBuild, ErrorBody]
     """


    return (await asyncio_detailed(
        build=build,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
