from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.build_custom_image_request import BuildCustomImageRequest
from ...models.custom_image_build import CustomImageBuild
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    custom_image: str,
    *,
    body: BuildCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/custom-images/{custom_image}:build".format(custom_image=custom_image,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImageBuild, ErrorBody]]:
    if response.status_code == 202:
        response_202 = CustomImageBuild.from_dict(response.json())



        return response_202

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

    if response.status_code == 422:
        response_422 = ErrorBody.from_dict(response.json())



        return response_422

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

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
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: BuildCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageBuild, ErrorBody]]:
    """ 构建自定义镜像

     为指定修订（缺省为已发布修订，没有时为最新修订）与 Runtime 版本（缺省为平台默认版本，必须是已发布版本）排队一次构建，
    返回 `202` 与排队中的构建。构建在构建机上按租户并发上限（默认 1）依次执行，进度见构建详情与日志；本月构建分钟配额
    （`image_build_minutes`）用尽时返回 `QUOTA_EXCEEDED`。被驳回的修订不能构建（`INVALID_STATE`）；租户策略
    `build_before_approval=false`
    时待审批的修订不能构建（`IMAGE_APPROVAL_REQUIRED`，`details.reason=build_before_approval_disabled`）；同一修订、Runtime
    版本与架构已有进行中的构建时返回
    `CONFLICT`（`details.build_id`）。部署未开启镜像构建（`image_build.enabled`，默认关闭）时返回 `BUILD_SERVICE_UNAVAILABLE`。
    权限同创建。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、
    `QUOTA_EXCEEDED`、`BUILD_SERVICE_UNAVAILABLE`、`IMAGE_APPROVAL_REQUIRED`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (BuildCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageBuild, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: BuildCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageBuild, ErrorBody]]:
    """ 构建自定义镜像

     为指定修订（缺省为已发布修订，没有时为最新修订）与 Runtime 版本（缺省为平台默认版本，必须是已发布版本）排队一次构建，
    返回 `202` 与排队中的构建。构建在构建机上按租户并发上限（默认 1）依次执行，进度见构建详情与日志；本月构建分钟配额
    （`image_build_minutes`）用尽时返回 `QUOTA_EXCEEDED`。被驳回的修订不能构建（`INVALID_STATE`）；租户策略
    `build_before_approval=false`
    时待审批的修订不能构建（`IMAGE_APPROVAL_REQUIRED`，`details.reason=build_before_approval_disabled`）；同一修订、Runtime
    版本与架构已有进行中的构建时返回
    `CONFLICT`（`details.build_id`）。部署未开启镜像构建（`image_build.enabled`，默认关闭）时返回 `BUILD_SERVICE_UNAVAILABLE`。
    权限同创建。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、
    `QUOTA_EXCEEDED`、`BUILD_SERVICE_UNAVAILABLE`、`IMAGE_APPROVAL_REQUIRED`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (BuildCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageBuild, ErrorBody]
     """


    return sync_detailed(
        custom_image=custom_image,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: BuildCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImageBuild, ErrorBody]]:
    """ 构建自定义镜像

     为指定修订（缺省为已发布修订，没有时为最新修订）与 Runtime 版本（缺省为平台默认版本，必须是已发布版本）排队一次构建，
    返回 `202` 与排队中的构建。构建在构建机上按租户并发上限（默认 1）依次执行，进度见构建详情与日志；本月构建分钟配额
    （`image_build_minutes`）用尽时返回 `QUOTA_EXCEEDED`。被驳回的修订不能构建（`INVALID_STATE`）；租户策略
    `build_before_approval=false`
    时待审批的修订不能构建（`IMAGE_APPROVAL_REQUIRED`，`details.reason=build_before_approval_disabled`）；同一修订、Runtime
    版本与架构已有进行中的构建时返回
    `CONFLICT`（`details.build_id`）。部署未开启镜像构建（`image_build.enabled`，默认关闭）时返回 `BUILD_SERVICE_UNAVAILABLE`。
    权限同创建。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、
    `QUOTA_EXCEEDED`、`BUILD_SERVICE_UNAVAILABLE`、`IMAGE_APPROVAL_REQUIRED`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (BuildCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImageBuild, ErrorBody]]
     """


    kwargs = _get_kwargs(
        custom_image=custom_image,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    custom_image: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: BuildCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImageBuild, ErrorBody]]:
    """ 构建自定义镜像

     为指定修订（缺省为已发布修订，没有时为最新修订）与 Runtime 版本（缺省为平台默认版本，必须是已发布版本）排队一次构建，
    返回 `202` 与排队中的构建。构建在构建机上按租户并发上限（默认 1）依次执行，进度见构建详情与日志；本月构建分钟配额
    （`image_build_minutes`）用尽时返回 `QUOTA_EXCEEDED`。被驳回的修订不能构建（`INVALID_STATE`）；租户策略
    `build_before_approval=false`
    时待审批的修订不能构建（`IMAGE_APPROVAL_REQUIRED`，`details.reason=build_before_approval_disabled`）；同一修订、Runtime
    版本与架构已有进行中的构建时返回
    `CONFLICT`（`details.build_id`）。部署未开启镜像构建（`image_build.enabled`，默认关闭）时返回 `BUILD_SERVICE_UNAVAILABLE`。
    权限同创建。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`、`CONFLICT`、
    `QUOTA_EXCEEDED`、`BUILD_SERVICE_UNAVAILABLE`、`IMAGE_APPROVAL_REQUIRED`。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (BuildCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImageBuild, ErrorBody]
     """


    return (await asyncio_detailed(
        custom_image=custom_image,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
