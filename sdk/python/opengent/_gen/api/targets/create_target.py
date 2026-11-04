from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_target_request import CreateTargetRequest
from ...models.error_body import ErrorBody
from ...models.target import Target
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: CreateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/targets",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Target]]:
    if response.status_code == 201:
        response_201 = Target.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Target]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Target]]:
    """ 接入机器

     租户管理员可接入全部目标类型；成员在租户安全策略 `allow_member_ssh_targets=true` 时只能自助接入 `type=ssh` 的机器。
    成员目标由服务端强制设为 `visibility=owner`、`access_mode=agent` 与标准隔离等级，只对所有者可见可用；关闭开关只冻结新建与新放置。
    支持 `docker`（在主机上执行安装命令，安装 Node Agent）与 `kubernetes`（K8s / K3s 模式 A：在能访问集群的终端执行
    安装命令，用 Helm 安装 Operator）；新机器默认租户共享。创建后生成注册令牌，令牌响应中的 `install_command`
    按机器类型生成。`sandbox`（沙箱平台，M2 U5）需要 `sandbox` 配置，没有节点与注册令牌，API Key 另行填写；`saas` 托管需要套餐开放
    （否则 `INVALID_STATE`，`details.reason=saas_not_allowed`）并设置
    `acknowledge_data_processing`。`sandbox.platform_entry=relay` 受中继设置
    `platform_entry_chooser` 约束（`PERMISSION_DENIED`，`details.reason` 为 `platform_entry_super_admin_only`
    / `relay_not_in_plan`）。
    超级管理员不再提供的驱动（`updateSandboxDriverSettings`）不能用于新目标（`INVALID_ARGUMENT`，`details.field=sandbox.driver`
    、
    `details.reason=driver_not_offered`）；`sandbox.settings` 不符合驱动要求时为
    `INVALID_ARGUMENT`（`details.field=sandbox.settings`）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（`sandbox.endpoint` /
    `sandbox.sandbox_url` 指向云元数据或链路本地地址）、`INVALID_STATE`、`CONFLICT`（名称已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateTargetRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Target]]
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
    body: CreateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Target]]:
    """ 接入机器

     租户管理员可接入全部目标类型；成员在租户安全策略 `allow_member_ssh_targets=true` 时只能自助接入 `type=ssh` 的机器。
    成员目标由服务端强制设为 `visibility=owner`、`access_mode=agent` 与标准隔离等级，只对所有者可见可用；关闭开关只冻结新建与新放置。
    支持 `docker`（在主机上执行安装命令，安装 Node Agent）与 `kubernetes`（K8s / K3s 模式 A：在能访问集群的终端执行
    安装命令，用 Helm 安装 Operator）；新机器默认租户共享。创建后生成注册令牌，令牌响应中的 `install_command`
    按机器类型生成。`sandbox`（沙箱平台，M2 U5）需要 `sandbox` 配置，没有节点与注册令牌，API Key 另行填写；`saas` 托管需要套餐开放
    （否则 `INVALID_STATE`，`details.reason=saas_not_allowed`）并设置
    `acknowledge_data_processing`。`sandbox.platform_entry=relay` 受中继设置
    `platform_entry_chooser` 约束（`PERMISSION_DENIED`，`details.reason` 为 `platform_entry_super_admin_only`
    / `relay_not_in_plan`）。
    超级管理员不再提供的驱动（`updateSandboxDriverSettings`）不能用于新目标（`INVALID_ARGUMENT`，`details.field=sandbox.driver`
    、
    `details.reason=driver_not_offered`）；`sandbox.settings` 不符合驱动要求时为
    `INVALID_ARGUMENT`（`details.field=sandbox.settings`）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（`sandbox.endpoint` /
    `sandbox.sandbox_url` 指向云元数据或链路本地地址）、`INVALID_STATE`、`CONFLICT`（名称已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateTargetRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Target]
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
    body: CreateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Target]]:
    """ 接入机器

     租户管理员可接入全部目标类型；成员在租户安全策略 `allow_member_ssh_targets=true` 时只能自助接入 `type=ssh` 的机器。
    成员目标由服务端强制设为 `visibility=owner`、`access_mode=agent` 与标准隔离等级，只对所有者可见可用；关闭开关只冻结新建与新放置。
    支持 `docker`（在主机上执行安装命令，安装 Node Agent）与 `kubernetes`（K8s / K3s 模式 A：在能访问集群的终端执行
    安装命令，用 Helm 安装 Operator）；新机器默认租户共享。创建后生成注册令牌，令牌响应中的 `install_command`
    按机器类型生成。`sandbox`（沙箱平台，M2 U5）需要 `sandbox` 配置，没有节点与注册令牌，API Key 另行填写；`saas` 托管需要套餐开放
    （否则 `INVALID_STATE`，`details.reason=saas_not_allowed`）并设置
    `acknowledge_data_processing`。`sandbox.platform_entry=relay` 受中继设置
    `platform_entry_chooser` 约束（`PERMISSION_DENIED`，`details.reason` 为 `platform_entry_super_admin_only`
    / `relay_not_in_plan`）。
    超级管理员不再提供的驱动（`updateSandboxDriverSettings`）不能用于新目标（`INVALID_ARGUMENT`，`details.field=sandbox.driver`
    、
    `details.reason=driver_not_offered`）；`sandbox.settings` 不符合驱动要求时为
    `INVALID_ARGUMENT`（`details.field=sandbox.settings`）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（`sandbox.endpoint` /
    `sandbox.sandbox_url` 指向云元数据或链路本地地址）、`INVALID_STATE`、`CONFLICT`（名称已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateTargetRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Target]]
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
    body: CreateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Target]]:
    """ 接入机器

     租户管理员可接入全部目标类型；成员在租户安全策略 `allow_member_ssh_targets=true` 时只能自助接入 `type=ssh` 的机器。
    成员目标由服务端强制设为 `visibility=owner`、`access_mode=agent` 与标准隔离等级，只对所有者可见可用；关闭开关只冻结新建与新放置。
    支持 `docker`（在主机上执行安装命令，安装 Node Agent）与 `kubernetes`（K8s / K3s 模式 A：在能访问集群的终端执行
    安装命令，用 Helm 安装 Operator）；新机器默认租户共享。创建后生成注册令牌，令牌响应中的 `install_command`
    按机器类型生成。`sandbox`（沙箱平台，M2 U5）需要 `sandbox` 配置，没有节点与注册令牌，API Key 另行填写；`saas` 托管需要套餐开放
    （否则 `INVALID_STATE`，`details.reason=saas_not_allowed`）并设置
    `acknowledge_data_processing`。`sandbox.platform_entry=relay` 受中继设置
    `platform_entry_chooser` 约束（`PERMISSION_DENIED`，`details.reason` 为 `platform_entry_super_admin_only`
    / `relay_not_in_plan`）。
    超级管理员不再提供的驱动（`updateSandboxDriverSettings`）不能用于新目标（`INVALID_ARGUMENT`，`details.field=sandbox.driver`
    、
    `details.reason=driver_not_offered`）；`sandbox.settings` 不符合驱动要求时为
    `INVALID_ARGUMENT`（`details.field=sandbox.settings`）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（`sandbox.endpoint` /
    `sandbox.sandbox_url` 指向云元数据或链路本地地址）、`INVALID_STATE`、`CONFLICT`（名称已存在）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateTargetRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Target]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
