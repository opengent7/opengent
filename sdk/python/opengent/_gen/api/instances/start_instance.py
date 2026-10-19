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
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:start".format(instance=instance,),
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
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 启动实例

     启动 `stopped` 的实例（休眠的实例用 `:wake`）。受同时运行实例数配额限制。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`（含项目已归档、所在节点正在排空）、`OPERATION_IN_PROGRESS`、`QUOTA_
    EXCEEDED`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
     """


    kwargs = _get_kwargs(
        instance=instance,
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
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 启动实例

     启动 `stopped` 的实例（休眠的实例用 `:wake`）。受同时运行实例数配额限制。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`（含项目已归档、所在节点正在排空）、`OPERATION_IN_PROGRESS`、`QUOTA_
    EXCEEDED`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return sync_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, InstanceOperation]]:
    """ 启动实例

     启动 `stopped` 的实例（休眠的实例用 `:wake`）。受同时运行实例数配额限制。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`（含项目已归档、所在节点正在排空）、`OPERATION_IN_PROGRESS`、`QUOTA_
    EXCEEDED`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceOperation]]
     """


    kwargs = _get_kwargs(
        instance=instance,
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
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, InstanceOperation]]:
    """ 启动实例

     启动 `stopped` 的实例（休眠的实例用 `:wake`）。受同时运行实例数配额限制。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_STATE`（含项目已归档、所在节点正在排空）、`OPERATION_IN_PROGRESS`、`QUOTA_
    EXCEEDED`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceOperation]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
