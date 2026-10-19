from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_desktop_release_request import CreateDesktopReleaseRequest
from ...models.desktop_release import DesktopRelease
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateDesktopReleaseRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/desktop-releases",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[DesktopRelease, ErrorBody]]:
    if response.status_code == 201:
        response_201 = DesktopRelease.from_dict(response.json())



        return response_201

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[DesktopRelease, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateDesktopReleaseRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[DesktopRelease, ErrorBody]]:
    """ 登记桌面端版本（超级管理员）

     只登记元数据，不上传文件或生成更新清单。先将 electron-builder 产物发布到 Gateway 下载目录。
    版本使用严格 SemVer（不带 v 前缀）。staging_percentage 只记录发布比例；实际分批由 YAML 中 stagingPercentage 控制。
    错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（通道、平台、架构、版本重复）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateDesktopReleaseRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DesktopRelease, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateDesktopReleaseRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[DesktopRelease, ErrorBody]]:
    """ 登记桌面端版本（超级管理员）

     只登记元数据，不上传文件或生成更新清单。先将 electron-builder 产物发布到 Gateway 下载目录。
    版本使用严格 SemVer（不带 v 前缀）。staging_percentage 只记录发布比例；实际分批由 YAML 中 stagingPercentage 控制。
    错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（通道、平台、架构、版本重复）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateDesktopReleaseRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DesktopRelease, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateDesktopReleaseRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[DesktopRelease, ErrorBody]]:
    """ 登记桌面端版本（超级管理员）

     只登记元数据，不上传文件或生成更新清单。先将 electron-builder 产物发布到 Gateway 下载目录。
    版本使用严格 SemVer（不带 v 前缀）。staging_percentage 只记录发布比例；实际分批由 YAML 中 stagingPercentage 控制。
    错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（通道、平台、架构、版本重复）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateDesktopReleaseRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[DesktopRelease, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateDesktopReleaseRequest,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[DesktopRelease, ErrorBody]]:
    """ 登记桌面端版本（超级管理员）

     只登记元数据，不上传文件或生成更新清单。先将 electron-builder 产物发布到 Gateway 下载目录。
    版本使用严格 SemVer（不带 v 前缀）。staging_percentage 只记录发布比例；实际分批由 YAML 中 stagingPercentage 控制。
    错误码：`UNAUTHENTICATED`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（通道、平台、架构、版本重复）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateDesktopReleaseRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[DesktopRelease, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
