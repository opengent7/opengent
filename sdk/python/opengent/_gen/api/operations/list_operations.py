from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_operations_actor_type import ListOperationsActorType
from ...models.list_operations_status import ListOperationsStatus
from ...models.operation_list import OperationList
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    status: Union[Unset, ListOperationsStatus] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    actor_type: Union[Unset, ListOperationsActorType] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token

    json_status: Union[Unset, str] = UNSET
    if not isinstance(status, Unset):
        json_status = status.value

    params["status"] = json_status

    params["project_id"] = project_id

    json_actor_type: Union[Unset, str] = UNSET
    if not isinstance(actor_type, Unset):
        json_actor_type = actor_type.value

    params["actor_type"] = json_actor_type


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/operations",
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
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    status: Union[Unset, ListOperationsStatus] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    actor_type: Union[Unset, ListOperationsActorType] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, OperationList]]:
    r""" 租户内的操作记录列表

     列出当前租户内的生命周期操作，按创建时间倒序（游标分页），每条记录附带实例名称与项目 ID（需求文档 §10.2.1 \"最近任务\"）。
    租户管理员查看全部项目，项目管理员只返回所管理的项目，其他角色 `PERMISSION_DENIED`。可按操作状态、项目与发起方类型筛选。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户或指定的 `project_id` 不存在 / 无权访问）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        status (Union[Unset, ListOperationsStatus]):
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        actor_type (Union[Unset, ListOperationsActorType]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, OperationList]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
status=status,
project_id=project_id,
actor_type=actor_type,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    status: Union[Unset, ListOperationsStatus] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    actor_type: Union[Unset, ListOperationsActorType] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, OperationList]]:
    r""" 租户内的操作记录列表

     列出当前租户内的生命周期操作，按创建时间倒序（游标分页），每条记录附带实例名称与项目 ID（需求文档 §10.2.1 \"最近任务\"）。
    租户管理员查看全部项目，项目管理员只返回所管理的项目，其他角色 `PERMISSION_DENIED`。可按操作状态、项目与发起方类型筛选。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户或指定的 `project_id` 不存在 / 无权访问）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        status (Union[Unset, ListOperationsStatus]):
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        actor_type (Union[Unset, ListOperationsActorType]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, OperationList]
     """


    return sync_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
status=status,
project_id=project_id,
actor_type=actor_type,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    status: Union[Unset, ListOperationsStatus] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    actor_type: Union[Unset, ListOperationsActorType] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, OperationList]]:
    r""" 租户内的操作记录列表

     列出当前租户内的生命周期操作，按创建时间倒序（游标分页），每条记录附带实例名称与项目 ID（需求文档 §10.2.1 \"最近任务\"）。
    租户管理员查看全部项目，项目管理员只返回所管理的项目，其他角色 `PERMISSION_DENIED`。可按操作状态、项目与发起方类型筛选。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户或指定的 `project_id` 不存在 / 无权访问）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        status (Union[Unset, ListOperationsStatus]):
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        actor_type (Union[Unset, ListOperationsActorType]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, OperationList]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
status=status,
project_id=project_id,
actor_type=actor_type,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    status: Union[Unset, ListOperationsStatus] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    actor_type: Union[Unset, ListOperationsActorType] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, OperationList]]:
    r""" 租户内的操作记录列表

     列出当前租户内的生命周期操作，按创建时间倒序（游标分页），每条记录附带实例名称与项目 ID（需求文档 §10.2.1 \"最近任务\"）。
    租户管理员查看全部项目，项目管理员只返回所管理的项目，其他角色 `PERMISSION_DENIED`。可按操作状态、项目与发起方类型筛选。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户或指定的 `project_id` 不存在 / 无权访问）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        status (Union[Unset, ListOperationsStatus]):
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        actor_type (Union[Unset, ListOperationsActorType]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, OperationList]
     """


    return (await asyncio_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
status=status,
project_id=project_id,
actor_type=actor_type,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
