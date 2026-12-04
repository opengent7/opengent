from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.target import Target
from ...models.update_target_request import UpdateTargetRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    target: str,
    *,
    body: UpdateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/targets/{target}".format(target=target,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Target]]:
    if response.status_code == 200:
        response_200 = Target.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Target]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Target]]:
    """ 修改机器

     租户管理员。`platform_entry` 只用于沙箱平台目标（其他类型为 `INVALID_ARGUMENT`），只影响之后新建的沙箱；选择 `relay` 而部署未配置中继地址时为
    `INVALID_STATE`（`details.reason=relay_not_configured`）。中继设置
    `platform_entry_chooser=super_admin_only`
    时只有超级管理员可以修改入口（`PERMISSION_DENIED`，`details.reason=platform_entry_super_admin_only`）；`by_plan`
    时套餐不允许中继的租户不能改为
    `relay`（`PERMISSION_DENIED`，`details.reason=relay_not_in_plan`）。`platform_entry_migration`
    同样只用于沙箱平台目标。`egress_mode`（M7-6）同样只用于沙箱平台目标，改为 `platform` 需要 `acknowledge_egress_losses=true`（否则 `INV
    ALID_ARGUMENT`，`details.field=acknowledge_egress_losses`）。`sandbox_settings`（D-
    083）只用于沙箱平台目标，省略的项不变，不符合驱动要求时为 `INVALID_ARGUMENT`（`details.field=sandbox_settings`）；修改写在审计
    `updateTarget` 的参数中（修改前后的设置）。`sandbox` 只用于沙箱平台目标，用于修改驱动、托管方式、平台 API 地址、沙箱流量地址、出站网络限制、并发限额、数据驻留地域、数据处
    理方与驱动选项（省略的项不变）；若目标上仍有未清除的实例，不能修改驱动、托管方式或寻址选项（`team_id`、`project_id`、`region`，返回
    `INVALID_STATE`，`details.reason=target_has_instances`）；修改连接相关字段且已配置 API Key 时立即用已保存的 Key 重新校验连通性。错误码
    ：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`INVALID_STATE`、`CONFLICT`
    。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTargetRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Target]]
     """


    kwargs = _get_kwargs(
        target=target,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Target]]:
    """ 修改机器

     租户管理员。`platform_entry` 只用于沙箱平台目标（其他类型为 `INVALID_ARGUMENT`），只影响之后新建的沙箱；选择 `relay` 而部署未配置中继地址时为
    `INVALID_STATE`（`details.reason=relay_not_configured`）。中继设置
    `platform_entry_chooser=super_admin_only`
    时只有超级管理员可以修改入口（`PERMISSION_DENIED`，`details.reason=platform_entry_super_admin_only`）；`by_plan`
    时套餐不允许中继的租户不能改为
    `relay`（`PERMISSION_DENIED`，`details.reason=relay_not_in_plan`）。`platform_entry_migration`
    同样只用于沙箱平台目标。`egress_mode`（M7-6）同样只用于沙箱平台目标，改为 `platform` 需要 `acknowledge_egress_losses=true`（否则 `INV
    ALID_ARGUMENT`，`details.field=acknowledge_egress_losses`）。`sandbox_settings`（D-
    083）只用于沙箱平台目标，省略的项不变，不符合驱动要求时为 `INVALID_ARGUMENT`（`details.field=sandbox_settings`）；修改写在审计
    `updateTarget` 的参数中（修改前后的设置）。`sandbox` 只用于沙箱平台目标，用于修改驱动、托管方式、平台 API 地址、沙箱流量地址、出站网络限制、并发限额、数据驻留地域、数据处
    理方与驱动选项（省略的项不变）；若目标上仍有未清除的实例，不能修改驱动、托管方式或寻址选项（`team_id`、`project_id`、`region`，返回
    `INVALID_STATE`，`details.reason=target_has_instances`）；修改连接相关字段且已配置 API Key 时立即用已保存的 Key 重新校验连通性。错误码
    ：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`INVALID_STATE`、`CONFLICT`
    。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTargetRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Target]
     """


    return sync_detailed(
        target=target,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, Target]]:
    """ 修改机器

     租户管理员。`platform_entry` 只用于沙箱平台目标（其他类型为 `INVALID_ARGUMENT`），只影响之后新建的沙箱；选择 `relay` 而部署未配置中继地址时为
    `INVALID_STATE`（`details.reason=relay_not_configured`）。中继设置
    `platform_entry_chooser=super_admin_only`
    时只有超级管理员可以修改入口（`PERMISSION_DENIED`，`details.reason=platform_entry_super_admin_only`）；`by_plan`
    时套餐不允许中继的租户不能改为
    `relay`（`PERMISSION_DENIED`，`details.reason=relay_not_in_plan`）。`platform_entry_migration`
    同样只用于沙箱平台目标。`egress_mode`（M7-6）同样只用于沙箱平台目标，改为 `platform` 需要 `acknowledge_egress_losses=true`（否则 `INV
    ALID_ARGUMENT`，`details.field=acknowledge_egress_losses`）。`sandbox_settings`（D-
    083）只用于沙箱平台目标，省略的项不变，不符合驱动要求时为 `INVALID_ARGUMENT`（`details.field=sandbox_settings`）；修改写在审计
    `updateTarget` 的参数中（修改前后的设置）。`sandbox` 只用于沙箱平台目标，用于修改驱动、托管方式、平台 API 地址、沙箱流量地址、出站网络限制、并发限额、数据驻留地域、数据处
    理方与驱动选项（省略的项不变）；若目标上仍有未清除的实例，不能修改驱动、托管方式或寻址选项（`team_id`、`project_id`、`region`，返回
    `INVALID_STATE`，`details.reason=target_has_instances`）；修改连接相关字段且已配置 API Key 时立即用已保存的 Key 重新校验连通性。错误码
    ：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`INVALID_STATE`、`CONFLICT`
    。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTargetRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Target]]
     """


    kwargs = _get_kwargs(
        target=target,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTargetRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, Target]]:
    """ 修改机器

     租户管理员。`platform_entry` 只用于沙箱平台目标（其他类型为 `INVALID_ARGUMENT`），只影响之后新建的沙箱；选择 `relay` 而部署未配置中继地址时为
    `INVALID_STATE`（`details.reason=relay_not_configured`）。中继设置
    `platform_entry_chooser=super_admin_only`
    时只有超级管理员可以修改入口（`PERMISSION_DENIED`，`details.reason=platform_entry_super_admin_only`）；`by_plan`
    时套餐不允许中继的租户不能改为
    `relay`（`PERMISSION_DENIED`，`details.reason=relay_not_in_plan`）。`platform_entry_migration`
    同样只用于沙箱平台目标。`egress_mode`（M7-6）同样只用于沙箱平台目标，改为 `platform` 需要 `acknowledge_egress_losses=true`（否则 `INV
    ALID_ARGUMENT`，`details.field=acknowledge_egress_losses`）。`sandbox_settings`（D-
    083）只用于沙箱平台目标，省略的项不变，不符合驱动要求时为 `INVALID_ARGUMENT`（`details.field=sandbox_settings`）；修改写在审计
    `updateTarget` 的参数中（修改前后的设置）。`sandbox` 只用于沙箱平台目标，用于修改驱动、托管方式、平台 API 地址、沙箱流量地址、出站网络限制、并发限额、数据驻留地域、数据处
    理方与驱动选项（省略的项不变）；若目标上仍有未清除的实例，不能修改驱动、托管方式或寻址选项（`team_id`、`project_id`、`region`，返回
    `INVALID_STATE`，`details.reason=target_has_instances`）；修改连接相关字段且已配置 API Key 时立即用已保存的 Key 重新校验连通性。错误码
    ：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`、`INVALID_STATE`、`CONFLICT`
    。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTargetRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Target]
     """


    return (await asyncio_detailed(
        target=target,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
