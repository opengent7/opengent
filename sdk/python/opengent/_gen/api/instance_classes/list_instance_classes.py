from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_class_list import InstanceClassList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["project_id"] = project_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/instance-classes",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceClassList]]:
    if response.status_code == 200:
        response_200 = InstanceClassList.from_dict(response.json())



        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceClassList]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceClassList]]:
    """ 实例规格列表

     租户的实例规格。指定 `project_id` 时只返回该项目可用的规格（调用者须能看到该项目）；不指定时返回全部规格，
    只允许租户管理员。首次读取时为已有租户补齐默认规格。
    错误码：`NOT_FOUND`（租户或项目）、`INVALID_ARGUMENT`（非管理员未指定项目）。

    Args:
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceClassList]]
     """


    kwargs = _get_kwargs(
        project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceClassList]]:
    """ 实例规格列表

     租户的实例规格。指定 `project_id` 时只返回该项目可用的规格（调用者须能看到该项目）；不指定时返回全部规格，
    只允许租户管理员。首次读取时为已有租户补齐默认规格。
    错误码：`NOT_FOUND`（租户或项目）、`INVALID_ARGUMENT`（非管理员未指定项目）。

    Args:
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceClassList]
     """


    return sync_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceClassList]]:
    """ 实例规格列表

     租户的实例规格。指定 `project_id` 时只返回该项目可用的规格（调用者须能看到该项目）；不指定时返回全部规格，
    只允许租户管理员。首次读取时为已有租户补齐默认规格。
    错误码：`NOT_FOUND`（租户或项目）、`INVALID_ARGUMENT`（非管理员未指定项目）。

    Args:
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceClassList]]
     """


    kwargs = _get_kwargs(
        project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceClassList]]:
    """ 实例规格列表

     租户的实例规格。指定 `project_id` 时只返回该项目可用的规格（调用者须能看到该项目）；不指定时返回全部规格，
    只允许租户管理员。首次读取时为已有租户补齐默认规格。
    错误码：`NOT_FOUND`（租户或项目）、`INVALID_ARGUMENT`（非管理员未指定项目）。

    Args:
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceClassList]
     """


    return (await asyncio_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
