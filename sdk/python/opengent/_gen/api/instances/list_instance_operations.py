from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.operation_list import OperationList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/instances/{instance}/operations".format(instance=instance,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, OperationList]]:
    if response.status_code == 200:
        response_200 = OperationList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, OperationList]]:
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
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, OperationList]]:
    r""" 实例的操作记录

     实例所有者、所在项目的项目管理员或租户管理员（需求文档 §10.2.3 \"操作记录\"）。实例全部生命周期操作（用户发起与系统发起，
    例如空闲休眠、回收），最新的在前；单个操作的进度见 `GET /operations/{id}`。错误码：`NOT_FOUND`（不存在、属于其他租户或
    无权查看）、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, OperationList]]
     """


    kwargs = _get_kwargs(
        instance=instance,
page_size=page_size,
page_token=page_token,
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
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, OperationList]]:
    r""" 实例的操作记录

     实例所有者、所在项目的项目管理员或租户管理员（需求文档 §10.2.3 \"操作记录\"）。实例全部生命周期操作（用户发起与系统发起，
    例如空闲休眠、回收），最新的在前；单个操作的进度见 `GET /operations/{id}`。错误码：`NOT_FOUND`（不存在、属于其他租户或
    无权查看）、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, OperationList]
     """


    return sync_detailed(
        instance=instance,
client=client,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, OperationList]]:
    r""" 实例的操作记录

     实例所有者、所在项目的项目管理员或租户管理员（需求文档 §10.2.3 \"操作记录\"）。实例全部生命周期操作（用户发起与系统发起，
    例如空闲休眠、回收），最新的在前；单个操作的进度见 `GET /operations/{id}`。错误码：`NOT_FOUND`（不存在、属于其他租户或
    无权查看）、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, OperationList]]
     """


    kwargs = _get_kwargs(
        instance=instance,
page_size=page_size,
page_token=page_token,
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
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, OperationList]]:
    r""" 实例的操作记录

     实例所有者、所在项目的项目管理员或租户管理员（需求文档 §10.2.3 \"操作记录\"）。实例全部生命周期操作（用户发起与系统发起，
    例如空闲休眠、回收），最新的在前；单个操作的进度见 `GET /operations/{id}`。错误码：`NOT_FOUND`（不存在、属于其他租户或
    无权查看）、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, OperationList]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
