from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_operation import InstanceOperation
from ...models.restore_instance_request import RestoreInstanceRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    body: RestoreInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:restore".format(instance=instance,),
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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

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
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: RestoreInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 恢复归档的实例

     长期未用回收后归档（`archived`）的实例在保留期（`archive_expires_at`）内可以恢复（需求文档 §5.3.4）：按当前规格重新调度、
    创建，再从回收快照恢复数据，期间为 `provisioning`，完成后为 `running`。实例所有者、项目管理员与租户管理员可以调用。
    配额按新建实例校验（归档实例不计入实例数）。`target_id` 指定所属项目可用的执行目标；省略时保持原目标。
    恢复失败时实例转为 `failed`，回收快照保留，可以经 `:rebuild` 再次恢复。
    错误码：`NOT_FOUND`（含执行目标）、`PERMISSION_DENIED`、`INVALID_STATE`（不是归档状态、回收快照不可用、项目已归档）、
    `OPERATION_IN_PROGRESS`、`QUOTA_EXCEEDED`、`UNAVAILABLE`（未配置对象存储）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RestoreInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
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
    body: RestoreInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 恢复归档的实例

     长期未用回收后归档（`archived`）的实例在保留期（`archive_expires_at`）内可以恢复（需求文档 §5.3.4）：按当前规格重新调度、
    创建，再从回收快照恢复数据，期间为 `provisioning`，完成后为 `running`。实例所有者、项目管理员与租户管理员可以调用。
    配额按新建实例校验（归档实例不计入实例数）。`target_id` 指定所属项目可用的执行目标；省略时保持原目标。
    恢复失败时实例转为 `failed`，回收快照保留，可以经 `:rebuild` 再次恢复。
    错误码：`NOT_FOUND`（含执行目标）、`PERMISSION_DENIED`、`INVALID_STATE`（不是归档状态、回收快照不可用、项目已归档）、
    `OPERATION_IN_PROGRESS`、`QUOTA_EXCEEDED`、`UNAVAILABLE`（未配置对象存储）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RestoreInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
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
    body: RestoreInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 恢复归档的实例

     长期未用回收后归档（`archived`）的实例在保留期（`archive_expires_at`）内可以恢复（需求文档 §5.3.4）：按当前规格重新调度、
    创建，再从回收快照恢复数据，期间为 `provisioning`，完成后为 `running`。实例所有者、项目管理员与租户管理员可以调用。
    配额按新建实例校验（归档实例不计入实例数）。`target_id` 指定所属项目可用的执行目标；省略时保持原目标。
    恢复失败时实例转为 `failed`，回收快照保留，可以经 `:rebuild` 再次恢复。
    错误码：`NOT_FOUND`（含执行目标）、`PERMISSION_DENIED`、`INVALID_STATE`（不是归档状态、回收快照不可用、项目已归档）、
    `OPERATION_IN_PROGRESS`、`QUOTA_EXCEEDED`、`UNAVAILABLE`（未配置对象存储）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RestoreInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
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
    body: RestoreInstanceRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 恢复归档的实例

     长期未用回收后归档（`archived`）的实例在保留期（`archive_expires_at`）内可以恢复（需求文档 §5.3.4）：按当前规格重新调度、
    创建，再从回收快照恢复数据，期间为 `provisioning`，完成后为 `running`。实例所有者、项目管理员与租户管理员可以调用。
    配额按新建实例校验（归档实例不计入实例数）。`target_id` 指定所属项目可用的执行目标；省略时保持原目标。
    恢复失败时实例转为 `failed`，回收快照保留，可以经 `:rebuild` 再次恢复。
    错误码：`NOT_FOUND`（含执行目标）、`PERMISSION_DENIED`、`INVALID_STATE`（不是归档状态、回收快照不可用、项目已归档）、
    `OPERATION_IN_PROGRESS`、`QUOTA_EXCEEDED`、`UNAVAILABLE`（未配置对象存储）。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (RestoreInstanceRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
