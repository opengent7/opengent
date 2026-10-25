from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_instance_request import CreateInstanceRequest
from ...models.error_body import ErrorBody
from ...models.instance_operation import InstanceOperation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceOperation]]:
    if response.status_code == 202:
        response_202 = InstanceOperation.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceOperation]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 创建实例

     项目成员、项目管理员或租户管理员在项目中为自己创建实例（异步，返回 202 与操作）。按租户、项目、成员三级配额校验
    实例总数与同时运行实例数（需求文档 §6.6）；使用平台默认 Runtime 版本；可指定项目可用的机器，否则由调度器选择。
    支持 `Idempotency-Key`（24 小时内重复请求返回同一操作）。
    错误码：`NOT_FOUND`（项目或机器不可见）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（同名实例）、
    `INVALID_STATE`（项目已归档、未设置默认 Runtime 版本）、`QUOTA_EXCEEDED`。
    以服务账号调用时必须给出 `owner_id`（缺少时 `INVALID_ARGUMENT`），实例归属该成员。
    自定义镜像（plan-custom-images.md 3.2、3.3）：按 `custom_image_id` → 项目默认 → 租户默认 → 平台标准镜像选择；使用自定义
    镜像时取平台默认 Runtime 版本上的构建，没有时取最新一个仍为 published、且有可用构建的版本（实例的 Runtime 版本随之确定），
    都没有时 `IMAGE_NOT_READY`（`details.build_status`）。项目不允许成员选择时 `PERMISSION_DENIED`
    （`details.reason=member_image_choice_disabled`）；镜像不可选时 `INVALID_ARGUMENT`（`details.reason`）；指定的机器不能
    运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`；沙箱目标按驱动的
    `capabilities.custom_image`）。
    沙箱目标在创建沙箱前为镜像准备镜像副本 / snapshot / 模板，失败时实例以 `IMAGE_PREPARE_FAILED` 失败（`status_message` 带原因）。
    `use_standard_image=true` 显式选择平台标准镜像（不使用项目 / 租户默认镜像）：项目管理员与租户管理员总是可以；项目成员要求项目
    同时开启 `member_image_choice` 与 `standard_image_choice`，否则
    `PERMISSION_DENIED`（`details.reason=standard_image_choice_disabled`）；
    与 `custom_image_id` 同时给出时 `INVALID_ARGUMENT`（第 77 项）。
    `agent_versions` 为实例选择内置 Agent 的已发布版本，规则同 `setInstanceAgentVersions`（第 249 项；租户不允许成员选择时
    `PERMISSION_DENIED`，`details.reason=member_version_choice_disabled`）。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 创建实例

     项目成员、项目管理员或租户管理员在项目中为自己创建实例（异步，返回 202 与操作）。按租户、项目、成员三级配额校验
    实例总数与同时运行实例数（需求文档 §6.6）；使用平台默认 Runtime 版本；可指定项目可用的机器，否则由调度器选择。
    支持 `Idempotency-Key`（24 小时内重复请求返回同一操作）。
    错误码：`NOT_FOUND`（项目或机器不可见）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（同名实例）、
    `INVALID_STATE`（项目已归档、未设置默认 Runtime 版本）、`QUOTA_EXCEEDED`。
    以服务账号调用时必须给出 `owner_id`（缺少时 `INVALID_ARGUMENT`），实例归属该成员。
    自定义镜像（plan-custom-images.md 3.2、3.3）：按 `custom_image_id` → 项目默认 → 租户默认 → 平台标准镜像选择；使用自定义
    镜像时取平台默认 Runtime 版本上的构建，没有时取最新一个仍为 published、且有可用构建的版本（实例的 Runtime 版本随之确定），
    都没有时 `IMAGE_NOT_READY`（`details.build_status`）。项目不允许成员选择时 `PERMISSION_DENIED`
    （`details.reason=member_image_choice_disabled`）；镜像不可选时 `INVALID_ARGUMENT`（`details.reason`）；指定的机器不能
    运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`；沙箱目标按驱动的
    `capabilities.custom_image`）。
    沙箱目标在创建沙箱前为镜像准备镜像副本 / snapshot / 模板，失败时实例以 `IMAGE_PREPARE_FAILED` 失败（`status_message` 带原因）。
    `use_standard_image=true` 显式选择平台标准镜像（不使用项目 / 租户默认镜像）：项目管理员与租户管理员总是可以；项目成员要求项目
    同时开启 `member_image_choice` 与 `standard_image_choice`，否则
    `PERMISSION_DENIED`（`details.reason=standard_image_choice_disabled`）；
    与 `custom_image_id` 同时给出时 `INVALID_ARGUMENT`（第 77 项）。
    `agent_versions` 为实例选择内置 Agent 的已发布版本，规则同 `setInstanceAgentVersions`（第 249 项；租户不允许成员选择时
    `PERMISSION_DENIED`，`details.reason=member_version_choice_disabled`）。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return sync_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 创建实例

     项目成员、项目管理员或租户管理员在项目中为自己创建实例（异步，返回 202 与操作）。按租户、项目、成员三级配额校验
    实例总数与同时运行实例数（需求文档 §6.6）；使用平台默认 Runtime 版本；可指定项目可用的机器，否则由调度器选择。
    支持 `Idempotency-Key`（24 小时内重复请求返回同一操作）。
    错误码：`NOT_FOUND`（项目或机器不可见）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（同名实例）、
    `INVALID_STATE`（项目已归档、未设置默认 Runtime 版本）、`QUOTA_EXCEEDED`。
    以服务账号调用时必须给出 `owner_id`（缺少时 `INVALID_ARGUMENT`），实例归属该成员。
    自定义镜像（plan-custom-images.md 3.2、3.3）：按 `custom_image_id` → 项目默认 → 租户默认 → 平台标准镜像选择；使用自定义
    镜像时取平台默认 Runtime 版本上的构建，没有时取最新一个仍为 published、且有可用构建的版本（实例的 Runtime 版本随之确定），
    都没有时 `IMAGE_NOT_READY`（`details.build_status`）。项目不允许成员选择时 `PERMISSION_DENIED`
    （`details.reason=member_image_choice_disabled`）；镜像不可选时 `INVALID_ARGUMENT`（`details.reason`）；指定的机器不能
    运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`；沙箱目标按驱动的
    `capabilities.custom_image`）。
    沙箱目标在创建沙箱前为镜像准备镜像副本 / snapshot / 模板，失败时实例以 `IMAGE_PREPARE_FAILED` 失败（`status_message` 带原因）。
    `use_standard_image=true` 显式选择平台标准镜像（不使用项目 / 租户默认镜像）：项目管理员与租户管理员总是可以；项目成员要求项目
    同时开启 `member_image_choice` 与 `standard_image_choice`，否则
    `PERMISSION_DENIED`（`details.reason=standard_image_choice_disabled`）；
    与 `custom_image_id` 同时给出时 `INVALID_ARGUMENT`（第 77 项）。
    `agent_versions` 为实例选择内置 Agent 的已发布版本，规则同 `setInstanceAgentVersions`（第 249 项；租户不允许成员选择时
    `PERMISSION_DENIED`，`details.reason=member_version_choice_disabled`）。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 创建实例

     项目成员、项目管理员或租户管理员在项目中为自己创建实例（异步，返回 202 与操作）。按租户、项目、成员三级配额校验
    实例总数与同时运行实例数（需求文档 §6.6）；使用平台默认 Runtime 版本；可指定项目可用的机器，否则由调度器选择。
    支持 `Idempotency-Key`（24 小时内重复请求返回同一操作）。
    错误码：`NOT_FOUND`（项目或机器不可见）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（同名实例）、
    `INVALID_STATE`（项目已归档、未设置默认 Runtime 版本）、`QUOTA_EXCEEDED`。
    以服务账号调用时必须给出 `owner_id`（缺少时 `INVALID_ARGUMENT`），实例归属该成员。
    自定义镜像（plan-custom-images.md 3.2、3.3）：按 `custom_image_id` → 项目默认 → 租户默认 → 平台标准镜像选择；使用自定义
    镜像时取平台默认 Runtime 版本上的构建，没有时取最新一个仍为 published、且有可用构建的版本（实例的 Runtime 版本随之确定），
    都没有时 `IMAGE_NOT_READY`（`details.build_status`）。项目不允许成员选择时 `PERMISSION_DENIED`
    （`details.reason=member_image_choice_disabled`）；镜像不可选时 `INVALID_ARGUMENT`（`details.reason`）；指定的机器不能
    运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`；沙箱目标按驱动的
    `capabilities.custom_image`）。
    沙箱目标在创建沙箱前为镜像准备镜像副本 / snapshot / 模板，失败时实例以 `IMAGE_PREPARE_FAILED` 失败（`status_message` 带原因）。
    `use_standard_image=true` 显式选择平台标准镜像（不使用项目 / 租户默认镜像）：项目管理员与租户管理员总是可以；项目成员要求项目
    同时开启 `member_image_choice` 与 `standard_image_choice`，否则
    `PERMISSION_DENIED`（`details.reason=standard_image_choice_disabled`）；
    与 `custom_image_id` 同时给出时 `INVALID_ARGUMENT`（第 77 项）。
    `agent_versions` 为实例选择内置 Agent 的已发布版本，规则同 `setInstanceAgentVersions`（第 249 项；租户不允许成员选择时
    `PERMISSION_DENIED`，`details.reason=member_version_choice_disabled`）。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (CreateInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
