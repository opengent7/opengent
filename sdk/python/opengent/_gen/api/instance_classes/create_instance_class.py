from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_class import InstanceClass
from ...models.instance_class_input import InstanceClassInput
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: InstanceClassInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instance-classes",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceClass]]:
    if response.status_code == 201:
        response_201 = InstanceClass.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceClass]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: InstanceClassInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceClass]]:
    """ 新建实例规格

     租户管理员。沙箱等级不得低于租户最低沙箱等级；允许 Docker 目标的规格在本版本中只能是 `standard`
    （Docker 上的 gVisor 为 P1）。`default: true` 时成为租户默认规格（默认规格必须对全部项目可用）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（key 已存在）、`NOT_FOUND`（项目）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (InstanceClassInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceClass]]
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
    body: InstanceClassInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceClass]]:
    """ 新建实例规格

     租户管理员。沙箱等级不得低于租户最低沙箱等级；允许 Docker 目标的规格在本版本中只能是 `standard`
    （Docker 上的 gVisor 为 P1）。`default: true` 时成为租户默认规格（默认规格必须对全部项目可用）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（key 已存在）、`NOT_FOUND`（项目）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (InstanceClassInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceClass]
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
    body: InstanceClassInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceClass]]:
    """ 新建实例规格

     租户管理员。沙箱等级不得低于租户最低沙箱等级；允许 Docker 目标的规格在本版本中只能是 `standard`
    （Docker 上的 gVisor 为 P1）。`default: true` 时成为租户默认规格（默认规格必须对全部项目可用）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（key 已存在）、`NOT_FOUND`（项目）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (InstanceClassInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceClass]]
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
    body: InstanceClassInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceClass]]:
    """ 新建实例规格

     租户管理员。沙箱等级不得低于租户最低沙箱等级；允许 Docker 目标的规格在本版本中只能是 `standard`
    （Docker 上的 gVisor 为 P1）。`default: true` 时成为租户默认规格（默认规格必须对全部项目可用）。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`CONFLICT`（key 已存在）、`NOT_FOUND`（项目）。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (InstanceClassInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceClass]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
