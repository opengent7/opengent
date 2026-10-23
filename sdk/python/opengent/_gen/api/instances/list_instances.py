from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_list import InstanceList
from ...models.list_instances_scope import ListInstancesScope
from ...models.list_instances_state_item import ListInstancesStateItem
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    scope: Union[Unset, ListInstancesScope] = ListInstancesScope.MINE,
    project_id: Union[Unset, str] = UNSET,
    state: Union[Unset, list[ListInstancesStateItem]] = UNSET,
    owner_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    custom_image_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token

    json_scope: Union[Unset, str] = UNSET
    if not isinstance(scope, Unset):
        json_scope = scope.value

    params["scope"] = json_scope

    params["project_id"] = project_id

    json_state: Union[Unset, list[str]] = UNSET
    if not isinstance(state, Unset):
        json_state = []
        for state_item_data in state:
            state_item = state_item_data.value
            json_state.append(state_item)


    params["state"] = json_state

    params["owner_id"] = owner_id

    params["target_id"] = target_id

    params["custom_image_id"] = custom_image_id

    params["q"] = q


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/instances",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceList]]:
    if response.status_code == 200:
        response_200 = InstanceList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceList]]:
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
    scope: Union[Unset, ListInstancesScope] = ListInstancesScope.MINE,
    project_id: Union[Unset, str] = UNSET,
    state: Union[Unset, list[ListInstancesStateItem]] = UNSET,
    owner_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    custom_image_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceList]]:
    """ 实例列表

     默认（`scope=mine`）只返回自己的实例；`scope=tenant` 返回调用者可管理的实例：租户管理员为全部实例，
    项目管理员为所管理项目中的实例与自己的实例，其他成员仍只有自己的实例。可按项目、状态、所有者、机器、自定义镜像筛选，
    `q` 按名称搜索（Admin Web 实例列表，需求文档 §10.2.3）。
    错误码：`NOT_FOUND`（租户、项目或自定义镜像）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        scope (Union[Unset, ListInstancesScope]):  Default: ListInstancesScope.MINE.
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        state (Union[Unset, list[ListInstancesStateItem]]):
        owner_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        target_id (Union[Unset, str]):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        custom_image_id (Union[Unset, str]):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceList]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
scope=scope,
project_id=project_id,
state=state,
owner_id=owner_id,
target_id=target_id,
custom_image_id=custom_image_id,
q=q,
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
    scope: Union[Unset, ListInstancesScope] = ListInstancesScope.MINE,
    project_id: Union[Unset, str] = UNSET,
    state: Union[Unset, list[ListInstancesStateItem]] = UNSET,
    owner_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    custom_image_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceList]]:
    """ 实例列表

     默认（`scope=mine`）只返回自己的实例；`scope=tenant` 返回调用者可管理的实例：租户管理员为全部实例，
    项目管理员为所管理项目中的实例与自己的实例，其他成员仍只有自己的实例。可按项目、状态、所有者、机器、自定义镜像筛选，
    `q` 按名称搜索（Admin Web 实例列表，需求文档 §10.2.3）。
    错误码：`NOT_FOUND`（租户、项目或自定义镜像）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        scope (Union[Unset, ListInstancesScope]):  Default: ListInstancesScope.MINE.
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        state (Union[Unset, list[ListInstancesStateItem]]):
        owner_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        target_id (Union[Unset, str]):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        custom_image_id (Union[Unset, str]):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceList]
     """


    return sync_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
scope=scope,
project_id=project_id,
state=state,
owner_id=owner_id,
target_id=target_id,
custom_image_id=custom_image_id,
q=q,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    scope: Union[Unset, ListInstancesScope] = ListInstancesScope.MINE,
    project_id: Union[Unset, str] = UNSET,
    state: Union[Unset, list[ListInstancesStateItem]] = UNSET,
    owner_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    custom_image_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceList]]:
    """ 实例列表

     默认（`scope=mine`）只返回自己的实例；`scope=tenant` 返回调用者可管理的实例：租户管理员为全部实例，
    项目管理员为所管理项目中的实例与自己的实例，其他成员仍只有自己的实例。可按项目、状态、所有者、机器、自定义镜像筛选，
    `q` 按名称搜索（Admin Web 实例列表，需求文档 §10.2.3）。
    错误码：`NOT_FOUND`（租户、项目或自定义镜像）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        scope (Union[Unset, ListInstancesScope]):  Default: ListInstancesScope.MINE.
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        state (Union[Unset, list[ListInstancesStateItem]]):
        owner_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        target_id (Union[Unset, str]):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        custom_image_id (Union[Unset, str]):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceList]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
scope=scope,
project_id=project_id,
state=state,
owner_id=owner_id,
target_id=target_id,
custom_image_id=custom_image_id,
q=q,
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
    scope: Union[Unset, ListInstancesScope] = ListInstancesScope.MINE,
    project_id: Union[Unset, str] = UNSET,
    state: Union[Unset, list[ListInstancesStateItem]] = UNSET,
    owner_id: Union[Unset, str] = UNSET,
    target_id: Union[Unset, str] = UNSET,
    custom_image_id: Union[Unset, str] = UNSET,
    q: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceList]]:
    """ 实例列表

     默认（`scope=mine`）只返回自己的实例；`scope=tenant` 返回调用者可管理的实例：租户管理员为全部实例，
    项目管理员为所管理项目中的实例与自己的实例，其他成员仍只有自己的实例。可按项目、状态、所有者、机器、自定义镜像筛选，
    `q` 按名称搜索（Admin Web 实例列表，需求文档 §10.2.3）。
    错误码：`NOT_FOUND`（租户、项目或自定义镜像）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        scope (Union[Unset, ListInstancesScope]):  Default: ListInstancesScope.MINE.
        project_id (Union[Unset, str]):  Example: prj_01j9z3k6x8q2w5e7r9t1y3u5i7.
        state (Union[Unset, list[ListInstancesStateItem]]):
        owner_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        target_id (Union[Unset, str]):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        custom_image_id (Union[Unset, str]):  Example: cim_01j9z3k6x8q2w5e7r9t1y3u5i7.
        q (Union[Unset, str]):  Example: acme.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceList]
     """


    return (await asyncio_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
scope=scope,
project_id=project_id,
state=state,
owner_id=owner_id,
target_id=target_id,
custom_image_id=custom_image_id,
q=q,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
