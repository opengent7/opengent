from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.operation import Operation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    operation: str,
    *,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/operations/{operation}:cancel".format(operation=operation,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Operation]]:
    if response.status_code == 202:
        response_202 = Operation.from_dict(response.json())



        return response_202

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Operation]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    operation: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Operation]]:
    """ 取消等待容量的操作

     取消正在等待容量的创建、重试、启动或唤醒（`cancellable=true`，D-115）：控制面没有找到放得下实例的节点（`waiting_reason=NO_CAPACITY`），
    或 K8s / K3s 集群中实例的 Pod 正在等待调度（`UNSCHEDULABLE`）。取消异步完成：已在集群中创建的 Pod 先撤回（卷保留），然后操作以
    `failed` + `error_code=CANCELLED` 结束，实例回到操作前的状态（创建、重试为 `failed`，启动为 `stopped`，唤醒为 `hibernated`）。
    已离开等待（开始启动）的操作不再取消，照常完成。重复取消返回同一操作。
    能对实例执行生命周期操作的用户（所有者、项目管理员、租户管理员）可以取消。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、
    `PERMISSION_DENIED`、`INVALID_STATE`（操作已结束或没有在等待容量）。

    Args:
        operation (str):  Example: op_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Operation]]
     """


    kwargs = _get_kwargs(
        operation=operation,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    operation: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Operation]]:
    """ 取消等待容量的操作

     取消正在等待容量的创建、重试、启动或唤醒（`cancellable=true`，D-115）：控制面没有找到放得下实例的节点（`waiting_reason=NO_CAPACITY`），
    或 K8s / K3s 集群中实例的 Pod 正在等待调度（`UNSCHEDULABLE`）。取消异步完成：已在集群中创建的 Pod 先撤回（卷保留），然后操作以
    `failed` + `error_code=CANCELLED` 结束，实例回到操作前的状态（创建、重试为 `failed`，启动为 `stopped`，唤醒为 `hibernated`）。
    已离开等待（开始启动）的操作不再取消，照常完成。重复取消返回同一操作。
    能对实例执行生命周期操作的用户（所有者、项目管理员、租户管理员）可以取消。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、
    `PERMISSION_DENIED`、`INVALID_STATE`（操作已结束或没有在等待容量）。

    Args:
        operation (str):  Example: op_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Operation]
     """


    return sync_detailed(
        operation=operation,
client=client,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    operation: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Operation]]:
    """ 取消等待容量的操作

     取消正在等待容量的创建、重试、启动或唤醒（`cancellable=true`，D-115）：控制面没有找到放得下实例的节点（`waiting_reason=NO_CAPACITY`），
    或 K8s / K3s 集群中实例的 Pod 正在等待调度（`UNSCHEDULABLE`）。取消异步完成：已在集群中创建的 Pod 先撤回（卷保留），然后操作以
    `failed` + `error_code=CANCELLED` 结束，实例回到操作前的状态（创建、重试为 `failed`，启动为 `stopped`，唤醒为 `hibernated`）。
    已离开等待（开始启动）的操作不再取消，照常完成。重复取消返回同一操作。
    能对实例执行生命周期操作的用户（所有者、项目管理员、租户管理员）可以取消。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、
    `PERMISSION_DENIED`、`INVALID_STATE`（操作已结束或没有在等待容量）。

    Args:
        operation (str):  Example: op_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Operation]]
     """


    kwargs = _get_kwargs(
        operation=operation,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    operation: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Operation]]:
    """ 取消等待容量的操作

     取消正在等待容量的创建、重试、启动或唤醒（`cancellable=true`，D-115）：控制面没有找到放得下实例的节点（`waiting_reason=NO_CAPACITY`），
    或 K8s / K3s 集群中实例的 Pod 正在等待调度（`UNSCHEDULABLE`）。取消异步完成：已在集群中创建的 Pod 先撤回（卷保留），然后操作以
    `failed` + `error_code=CANCELLED` 结束，实例回到操作前的状态（创建、重试为 `failed`，启动为 `stopped`，唤醒为 `hibernated`）。
    已离开等待（开始启动）的操作不再取消，照常完成。重复取消返回同一操作。
    能对实例执行生命周期操作的用户（所有者、项目管理员、租户管理员）可以取消。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、
    `PERMISSION_DENIED`、`INVALID_STATE`（操作已结束或没有在等待容量）。

    Args:
        operation (str):  Example: op_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Operation]
     """


    return (await asyncio_detailed(
        operation=operation,
client=client,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
