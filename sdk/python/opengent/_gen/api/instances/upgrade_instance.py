from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.upgrade_instance_request import UpgradeInstanceRequest
from ...models.upgrade_instance_response import UpgradeInstanceResponse
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    body: UpgradeInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:upgrade".format(instance=instance,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, UpgradeInstanceResponse]]:
    if response.status_code == 200:
        response_200 = UpgradeInstanceResponse.from_dict(response.json())



        return response_200

    if response.status_code == 202:
        response_202 = UpgradeInstanceResponse.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, UpgradeInstanceResponse]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpgradeInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, UpgradeInstanceResponse]]:
    """ 升级实例的 Runtime

     把实例升级到已发布的 Runtime 版本（需求文档 §5.2.1、§9.6），省略 `runtime_version_id` 时为平台默认版本；持久卷不变。
    运行中的实例立即以重启生效（`202` + 操作，期间为 `restarting`）；休眠或停止的实例只记录待生效版本
    （`pending_runtime_version_id`），下次启动时生效，返回 `200` 且没有操作。
    可同时换镜像（`custom_image_id`，null 换回平台标准镜像），与版本一起待生效（`pending_image`）。使用自定义镜像时，镜像在
    目标版本上必须有可用构建，否则 `IMAGE_NOT_READY`（`details.build_status`）；项目不允许成员选择镜像时换到其他镜像返回
    `PERMISSION_DENIED`；实例所在的机器不能运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`）。
    沙箱目标上已创建的沙箱不随版本或镜像变更重建：新的版本与镜像在沙箱重新创建（`:rebuild`）后才实际运行。
    租户镜像策略 `upgrade_when_image_not_ready=wait`（第 76 项）时，镜像在目标版本上没有可用构建不返回 `IMAGE_NOT_READY`：版本与
    镜像记为待生效、按需排队构建（不计构建分钟），返回 `200` 且 `waiting_image=true`（运行中的实例不重启）；构建就绪后在下次
    启动时生效。
    错误码：`NOT_FOUND`（实例、版本或镜像）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`（版本未发布、镜像不可选）、`INVALID_STATE`
    （已是该版本与镜像、当前状态不允许、未设置默认版本）、`OPERATION_IN_PROGRESS`、`IMAGE_NOT_READY`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpgradeInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, UpgradeInstanceResponse]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpgradeInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, UpgradeInstanceResponse]]:
    """ 升级实例的 Runtime

     把实例升级到已发布的 Runtime 版本（需求文档 §5.2.1、§9.6），省略 `runtime_version_id` 时为平台默认版本；持久卷不变。
    运行中的实例立即以重启生效（`202` + 操作，期间为 `restarting`）；休眠或停止的实例只记录待生效版本
    （`pending_runtime_version_id`），下次启动时生效，返回 `200` 且没有操作。
    可同时换镜像（`custom_image_id`，null 换回平台标准镜像），与版本一起待生效（`pending_image`）。使用自定义镜像时，镜像在
    目标版本上必须有可用构建，否则 `IMAGE_NOT_READY`（`details.build_status`）；项目不允许成员选择镜像时换到其他镜像返回
    `PERMISSION_DENIED`；实例所在的机器不能运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`）。
    沙箱目标上已创建的沙箱不随版本或镜像变更重建：新的版本与镜像在沙箱重新创建（`:rebuild`）后才实际运行。
    租户镜像策略 `upgrade_when_image_not_ready=wait`（第 76 项）时，镜像在目标版本上没有可用构建不返回 `IMAGE_NOT_READY`：版本与
    镜像记为待生效、按需排队构建（不计构建分钟），返回 `200` 且 `waiting_image=true`（运行中的实例不重启）；构建就绪后在下次
    启动时生效。
    错误码：`NOT_FOUND`（实例、版本或镜像）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`（版本未发布、镜像不可选）、`INVALID_STATE`
    （已是该版本与镜像、当前状态不允许、未设置默认版本）、`OPERATION_IN_PROGRESS`、`IMAGE_NOT_READY`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpgradeInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, UpgradeInstanceResponse]
     """


    return sync_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpgradeInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, UpgradeInstanceResponse]]:
    """ 升级实例的 Runtime

     把实例升级到已发布的 Runtime 版本（需求文档 §5.2.1、§9.6），省略 `runtime_version_id` 时为平台默认版本；持久卷不变。
    运行中的实例立即以重启生效（`202` + 操作，期间为 `restarting`）；休眠或停止的实例只记录待生效版本
    （`pending_runtime_version_id`），下次启动时生效，返回 `200` 且没有操作。
    可同时换镜像（`custom_image_id`，null 换回平台标准镜像），与版本一起待生效（`pending_image`）。使用自定义镜像时，镜像在
    目标版本上必须有可用构建，否则 `IMAGE_NOT_READY`（`details.build_status`）；项目不允许成员选择镜像时换到其他镜像返回
    `PERMISSION_DENIED`；实例所在的机器不能运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`）。
    沙箱目标上已创建的沙箱不随版本或镜像变更重建：新的版本与镜像在沙箱重新创建（`:rebuild`）后才实际运行。
    租户镜像策略 `upgrade_when_image_not_ready=wait`（第 76 项）时，镜像在目标版本上没有可用构建不返回 `IMAGE_NOT_READY`：版本与
    镜像记为待生效、按需排队构建（不计构建分钟），返回 `200` 且 `waiting_image=true`（运行中的实例不重启）；构建就绪后在下次
    启动时生效。
    错误码：`NOT_FOUND`（实例、版本或镜像）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`（版本未发布、镜像不可选）、`INVALID_STATE`
    （已是该版本与镜像、当前状态不允许、未设置默认版本）、`OPERATION_IN_PROGRESS`、`IMAGE_NOT_READY`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpgradeInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, UpgradeInstanceResponse]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpgradeInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, UpgradeInstanceResponse]]:
    """ 升级实例的 Runtime

     把实例升级到已发布的 Runtime 版本（需求文档 §5.2.1、§9.6），省略 `runtime_version_id` 时为平台默认版本；持久卷不变。
    运行中的实例立即以重启生效（`202` + 操作，期间为 `restarting`）；休眠或停止的实例只记录待生效版本
    （`pending_runtime_version_id`），下次启动时生效，返回 `200` 且没有操作。
    可同时换镜像（`custom_image_id`，null 换回平台标准镜像），与版本一起待生效（`pending_image`）。使用自定义镜像时，镜像在
    目标版本上必须有可用构建，否则 `IMAGE_NOT_READY`（`details.build_status`）；项目不允许成员选择镜像时换到其他镜像返回
    `PERMISSION_DENIED`；实例所在的机器不能运行自定义镜像时 `INVALID_ARGUMENT`（`details.reason=custom_image_unsupported`）。
    沙箱目标上已创建的沙箱不随版本或镜像变更重建：新的版本与镜像在沙箱重新创建（`:rebuild`）后才实际运行。
    租户镜像策略 `upgrade_when_image_not_ready=wait`（第 76 项）时，镜像在目标版本上没有可用构建不返回 `IMAGE_NOT_READY`：版本与
    镜像记为待生效、按需排队构建（不计构建分钟），返回 `200` 且 `waiting_image=true`（运行中的实例不重启）；构建就绪后在下次
    启动时生效。
    错误码：`NOT_FOUND`（实例、版本或镜像）、`PERMISSION_DENIED`、`INVALID_ARGUMENT`（版本未发布、镜像不可选）、`INVALID_STATE`
    （已是该版本与镜像、当前状态不允许、未设置默认版本）、`OPERATION_IN_PROGRESS`、`IMAGE_NOT_READY`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (UpgradeInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, UpgradeInstanceResponse]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
