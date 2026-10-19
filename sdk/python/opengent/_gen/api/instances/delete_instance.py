from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_operation import InstanceOperation
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    force: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["force"] = force


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "delete",
        "url": "/instances/{instance}".format(instance=instance,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceOperation]]:
    if response.status_code == 202:
        response_202 = InstanceOperation.from_dict(response.json())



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
    force: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 删除实例

     立即释放计算资源，实例进入 `delete_pending`，宽限期（24 小时）内可撤销；到期后删除容器与持久卷（需求文档 §5.3.5）。
    `force=true`（仅项目管理员、租户管理员）跳过宽限期立即清除。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`、`OPERATION_IN_PROGRESS`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        force (Union[Unset, bool]):  Default: False.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
     """


    kwargs = _get_kwargs(
        instance=instance,
force=force,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    force: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 删除实例

     立即释放计算资源，实例进入 `delete_pending`，宽限期（24 小时）内可撤销；到期后删除容器与持久卷（需求文档 §5.3.5）。
    `force=true`（仅项目管理员、租户管理员）跳过宽限期立即清除。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`、`OPERATION_IN_PROGRESS`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        force (Union[Unset, bool]):  Default: False.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return sync_detailed(
        instance=instance,
client=client,
force=force,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    force: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 删除实例

     立即释放计算资源，实例进入 `delete_pending`，宽限期（24 小时）内可撤销；到期后删除容器与持久卷（需求文档 §5.3.5）。
    `force=true`（仅项目管理员、租户管理员）跳过宽限期立即清除。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`、`OPERATION_IN_PROGRESS`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        force (Union[Unset, bool]):  Default: False.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
     """


    kwargs = _get_kwargs(
        instance=instance,
force=force,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    force: Union[Unset, bool] = False,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 删除实例

     立即释放计算资源，实例进入 `delete_pending`，宽限期（24 小时）内可撤销；到期后删除容器与持久卷（需求文档 §5.3.5）。
    `force=true`（仅项目管理员、租户管理员）跳过宽限期立即清除。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`、`OPERATION_IN_PROGRESS`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        force (Union[Unset, bool]):  Default: False.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
force=force,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
