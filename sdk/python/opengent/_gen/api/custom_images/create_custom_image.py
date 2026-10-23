from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_custom_image_request import CreateCustomImageRequest
from ...models.custom_image import CustomImage
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/custom-images",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[CustomImage, ErrorBody]]:
    if response.status_code == 201:
        response_201 = CustomImage.from_dict(response.json())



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

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if response.status_code == 422:
        response_422 = ErrorBody.from_dict(response.json())



        return response_422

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
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImage, ErrorBody]]:
    """ 新建自定义镜像

     省略 `project_id` 为租户公用镜像（租户管理员）；指定 `project_id` 为该项目的项目自用镜像（租户管理员或该项目的项目管理员）。
    同时创建修订 1：平台校验结构化规范并渲染 Dockerfile（D-081）。项目自用镜像的修订默认需要租户管理员审批后才能发布
    （租户管理员本人创建的修订直接为已批准）。`allowed_project_ids` 只用于租户公用镜像，空数组表示全部项目。
    受租户配额 `custom_images` 限制；项目自用镜像另受项目配额 `custom_images`（该项目的项目自用镜像数）限制。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`IMAGE_SPEC_INVALID`（`details.violations`
    列出每一处违规）、
    `QUOTA_EXCEEDED`（`details.scope` 为 `tenant` 或
    `project`，`details.quota=custom_images`）、`CONFLICT`（key 已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImage, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImage, ErrorBody]]:
    """ 新建自定义镜像

     省略 `project_id` 为租户公用镜像（租户管理员）；指定 `project_id` 为该项目的项目自用镜像（租户管理员或该项目的项目管理员）。
    同时创建修订 1：平台校验结构化规范并渲染 Dockerfile（D-081）。项目自用镜像的修订默认需要租户管理员审批后才能发布
    （租户管理员本人创建的修订直接为已批准）。`allowed_project_ids` 只用于租户公用镜像，空数组表示全部项目。
    受租户配额 `custom_images` 限制；项目自用镜像另受项目配额 `custom_images`（该项目的项目自用镜像数）限制。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`IMAGE_SPEC_INVALID`（`details.violations`
    列出每一处违规）、
    `QUOTA_EXCEEDED`（`details.scope` 为 `tenant` 或
    `project`，`details.quota=custom_images`）、`CONFLICT`（key 已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImage, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[CustomImage, ErrorBody]]:
    """ 新建自定义镜像

     省略 `project_id` 为租户公用镜像（租户管理员）；指定 `project_id` 为该项目的项目自用镜像（租户管理员或该项目的项目管理员）。
    同时创建修订 1：平台校验结构化规范并渲染 Dockerfile（D-081）。项目自用镜像的修订默认需要租户管理员审批后才能发布
    （租户管理员本人创建的修订直接为已批准）。`allowed_project_ids` 只用于租户公用镜像，空数组表示全部项目。
    受租户配额 `custom_images` 限制；项目自用镜像另受项目配额 `custom_images`（该项目的项目自用镜像数）限制。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`IMAGE_SPEC_INVALID`（`details.violations`
    列出每一处违规）、
    `QUOTA_EXCEEDED`（`details.scope` 为 `tenant` 或
    `project`，`details.quota=custom_images`）、`CONFLICT`（key 已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[CustomImage, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateCustomImageRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[CustomImage, ErrorBody]]:
    """ 新建自定义镜像

     省略 `project_id` 为租户公用镜像（租户管理员）；指定 `project_id` 为该项目的项目自用镜像（租户管理员或该项目的项目管理员）。
    同时创建修订 1：平台校验结构化规范并渲染 Dockerfile（D-081）。项目自用镜像的修订默认需要租户管理员审批后才能发布
    （租户管理员本人创建的修订直接为已批准）。`allowed_project_ids` 只用于租户公用镜像，空数组表示全部项目。
    受租户配额 `custom_images` 限制；项目自用镜像另受项目配额 `custom_images`（该项目的项目自用镜像数）限制。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`IMAGE_SPEC_INVALID`（`details.violations`
    列出每一处违规）、
    `QUOTA_EXCEEDED`（`details.scope` 为 `tenant` 或
    `project`，`details.quota=custom_images`）、`CONFLICT`（key 已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateCustomImageRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[CustomImage, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
