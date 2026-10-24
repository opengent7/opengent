from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.custom_image import CustomImage
from ...models.error_body import ErrorBody
from ...models.publish_custom_image_request import PublishCustomImageRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    custom_image: str,
    *,
    body: PublishCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/custom-images/{custom_image}:publish".format(custom_image=custom_image,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImage, ErrorBody]]:
    if response.status_code == 200:
        response_200 = CustomImage.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[CustomImage, ErrorBody]]:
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
    body: PublishCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImage, ErrorBody]]:
    """ 发布修订

     把指定修订设为镜像的已发布修订（成员可选、CI5 起实例按它解析构建），弃用的镜像同时恢复为可用。要求：修订不需要审批或已被
    批准（否则 `IMAGE_APPROVAL_REQUIRED`）；修订在仍为 published 的 Runtime 版本上有成功的构建，即通过结构检查、冒烟、漏洞扫描
    （或已豁免）与在线验证（或不需要验证）——没有时，最近一次构建被扫描策略拒绝返回 `IMAGE_SCAN_BLOCKED`（`details.build_id`），
    否则返回 `IMAGE_NOT_READY`（`details.build_status` 为最近一次构建的状态，没有构建时为空）。权限同修改镜像（项目自用镜像的
    项目管理员可以发布已批准的修订）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`IMAGE_APPROVAL_REQUIRED`、
    `IMAGE_NOT_READY`、`IMAGE_SCAN_BLOCKED`。使用该镜像的实例记为待生效：`rollout`（缺省为租户策略 `revision_rollout`）为
    `on_next_start` 时下次启动生效，`when_idle` 时运行中的实例在构建就绪且空闲后由平台重启生效（固定的实例除外）。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (PublishCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImage, ErrorBody]]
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
    body: PublishCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImage, ErrorBody]]:
    """ 发布修订

     把指定修订设为镜像的已发布修订（成员可选、CI5 起实例按它解析构建），弃用的镜像同时恢复为可用。要求：修订不需要审批或已被
    批准（否则 `IMAGE_APPROVAL_REQUIRED`）；修订在仍为 published 的 Runtime 版本上有成功的构建，即通过结构检查、冒烟、漏洞扫描
    （或已豁免）与在线验证（或不需要验证）——没有时，最近一次构建被扫描策略拒绝返回 `IMAGE_SCAN_BLOCKED`（`details.build_id`），
    否则返回 `IMAGE_NOT_READY`（`details.build_status` 为最近一次构建的状态，没有构建时为空）。权限同修改镜像（项目自用镜像的
    项目管理员可以发布已批准的修订）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`IMAGE_APPROVAL_REQUIRED`、
    `IMAGE_NOT_READY`、`IMAGE_SCAN_BLOCKED`。使用该镜像的实例记为待生效：`rollout`（缺省为租户策略 `revision_rollout`）为
    `on_next_start` 时下次启动生效，`when_idle` 时运行中的实例在构建就绪且空闲后由平台重启生效（固定的实例除外）。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (PublishCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImage, ErrorBody]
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
    body: PublishCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImage, ErrorBody]]:
    """ 发布修订

     把指定修订设为镜像的已发布修订（成员可选、CI5 起实例按它解析构建），弃用的镜像同时恢复为可用。要求：修订不需要审批或已被
    批准（否则 `IMAGE_APPROVAL_REQUIRED`）；修订在仍为 published 的 Runtime 版本上有成功的构建，即通过结构检查、冒烟、漏洞扫描
    （或已豁免）与在线验证（或不需要验证）——没有时，最近一次构建被扫描策略拒绝返回 `IMAGE_SCAN_BLOCKED`（`details.build_id`），
    否则返回 `IMAGE_NOT_READY`（`details.build_status` 为最近一次构建的状态，没有构建时为空）。权限同修改镜像（项目自用镜像的
    项目管理员可以发布已批准的修订）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`IMAGE_APPROVAL_REQUIRED`、
    `IMAGE_NOT_READY`、`IMAGE_SCAN_BLOCKED`。使用该镜像的实例记为待生效：`rollout`（缺省为租户策略 `revision_rollout`）为
    `on_next_start` 时下次启动生效，`when_idle` 时运行中的实例在构建就绪且空闲后由平台重启生效（固定的实例除外）。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (PublishCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImage, ErrorBody]]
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
    body: PublishCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImage, ErrorBody]]:
    """ 发布修订

     把指定修订设为镜像的已发布修订（成员可选、CI5 起实例按它解析构建），弃用的镜像同时恢复为可用。要求：修订不需要审批或已被
    批准（否则 `IMAGE_APPROVAL_REQUIRED`）；修订在仍为 published 的 Runtime 版本上有成功的构建，即通过结构检查、冒烟、漏洞扫描
    （或已豁免）与在线验证（或不需要验证）——没有时，最近一次构建被扫描策略拒绝返回 `IMAGE_SCAN_BLOCKED`（`details.build_id`），
    否则返回 `IMAGE_NOT_READY`（`details.build_status` 为最近一次构建的状态，没有构建时为空）。权限同修改镜像（项目自用镜像的
    项目管理员可以发布已批准的修订）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`IMAGE_APPROVAL_REQUIRED`、
    `IMAGE_NOT_READY`、`IMAGE_SCAN_BLOCKED`。使用该镜像的实例记为待生效：`rollout`（缺省为租户策略 `revision_rollout`）为
    `on_next_start` 时下次启动生效，`when_idle` 时运行中的实例在构建就绪且空闲后由平台重启生效（固定的实例除外）。

    Args:
        custom_image (str):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (PublishCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImage, ErrorBody]
     """


    return (await asyncio_detailed(
        custom_image=custom_image,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
