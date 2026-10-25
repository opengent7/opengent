from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_event_list import InstanceEventList
from ...models.list_instance_events_type_item import ListInstanceEventsTypeItem
from ...types import UNSET, Response, Unset


def _get_kwargs(
    instance: str,
    *,
    type_: Union[Unset, list[ListInstanceEventsTypeItem]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    json_type_: Union[Unset, list[str]] = UNSET
    if not isinstance(type_, Unset):
        json_type_ = []
        for type_item_data in type_:
            type_item = type_item_data.value
            json_type_.append(type_item)


    params["type"] = json_type_

    params["page_size"] = page_size

    params["page_token"] = page_token


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/instances/{instance}/events".format(instance=instance,),
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceEventList]]:
    if response.status_code == 200:
        response_200 = InstanceEventList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceEventList]]:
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
    type_: Union[Unset, list[ListInstanceEventsTypeItem]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceEventList]]:
    """ 实例事件

     实例所有者、所在项目的项目管理员或租户管理员。返回该实例最近的事件（与 `GET /events/stream` 推送的事件相同，保留 24 小时），
    最新的在前：`instance.updated`（状态摘要）、`operation.updated`（操作的状态与阶段）、`instance.warning`（`data` 的字段见
    `streamEvents`）。`type` 可多选筛选。事件只含状态、原因与平台生成的简短说明，不含会话内容。更早的生命周期记录见
    `GET /instances/{id}/operations`。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        type_ (Union[Unset, list[ListInstanceEventsTypeItem]]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceEventList]]
     """


    kwargs = _get_kwargs(
        instance=instance,
type_=type_,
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
    type_: Union[Unset, list[ListInstanceEventsTypeItem]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceEventList]]:
    """ 实例事件

     实例所有者、所在项目的项目管理员或租户管理员。返回该实例最近的事件（与 `GET /events/stream` 推送的事件相同，保留 24 小时），
    最新的在前：`instance.updated`（状态摘要）、`operation.updated`（操作的状态与阶段）、`instance.warning`（`data` 的字段见
    `streamEvents`）。`type` 可多选筛选。事件只含状态、原因与平台生成的简短说明，不含会话内容。更早的生命周期记录见
    `GET /instances/{id}/operations`。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        type_ (Union[Unset, list[ListInstanceEventsTypeItem]]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceEventList]
     """


    return sync_detailed(
        instance=instance,
client=client,
type_=type_,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    type_: Union[Unset, list[ListInstanceEventsTypeItem]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceEventList]]:
    """ 实例事件

     实例所有者、所在项目的项目管理员或租户管理员。返回该实例最近的事件（与 `GET /events/stream` 推送的事件相同，保留 24 小时），
    最新的在前：`instance.updated`（状态摘要）、`operation.updated`（操作的状态与阶段）、`instance.warning`（`data` 的字段见
    `streamEvents`）。`type` 可多选筛选。事件只含状态、原因与平台生成的简短说明，不含会话内容。更早的生命周期记录见
    `GET /instances/{id}/operations`。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        type_ (Union[Unset, list[ListInstanceEventsTypeItem]]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceEventList]]
     """


    kwargs = _get_kwargs(
        instance=instance,
type_=type_,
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
    type_: Union[Unset, list[ListInstanceEventsTypeItem]] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceEventList]]:
    """ 实例事件

     实例所有者、所在项目的项目管理员或租户管理员。返回该实例最近的事件（与 `GET /events/stream` 推送的事件相同，保留 24 小时），
    最新的在前：`instance.updated`（状态摘要）、`operation.updated`（操作的状态与阶段）、`instance.warning`（`data` 的字段见
    `streamEvents`）。`type` 可多选筛选。事件只含状态、原因与平台生成的简短说明，不含会话内容。更早的生命周期记录见
    `GET /instances/{id}/operations`。错误码：`NOT_FOUND`（不存在、属于其他租户或无权查看）、`INVALID_ARGUMENT`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        type_ (Union[Unset, list[ListInstanceEventsTypeItem]]):
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceEventList]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
type_=type_,
page_size=page_size,
page_token=page_token,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
