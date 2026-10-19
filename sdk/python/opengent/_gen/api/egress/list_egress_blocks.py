import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_block_list import EgressBlockList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    instance_id: Union[Unset, str] = UNSET,
    host: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token

    params["instance_id"] = instance_id

    params["host"] = host

    json_since: Union[Unset, str] = UNSET
    if not isinstance(since, Unset):
        json_since = since.isoformat()
    params["since"] = json_since

    json_until: Union[Unset, str] = UNSET
    if not isinstance(until, Unset):
        json_until = until.isoformat()
    params["until"] = json_until


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/egress-blocks",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressBlockList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EgressBlockList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressBlockList, ErrorBody]]:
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
    instance_id: Union[Unset, str] = UNSET,
    host: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressBlockList, ErrorBody]]:
    r""" 出站拦截记录

     出站代理拦截的访问（需求文档 §8.6.7\"可观测\"），保存 7 天，用来排查\"npm install 失败\"一类问题。只含目标与原因，
    不含内容；同一实例、目标、端口与原因在节点上合并（`count`）。租户管理员看本租户全部；其他成员看自己的实例，
    项目管理员另看所管理项目中的实例。按最近一次出现倒序，游标分页。错误码：`NOT_FOUND`（租户）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        instance_id (Union[Unset, str]):
        host (Union[Unset, str]):
        since (Union[Unset, datetime.datetime]):  Example: 2026-10-01T00:00:00Z.
        until (Union[Unset, datetime.datetime]):  Example: 2026-10-13T00:00:00Z.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressBlockList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
instance_id=instance_id,
host=host,
since=since,
until=until,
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
    instance_id: Union[Unset, str] = UNSET,
    host: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressBlockList, ErrorBody]]:
    r""" 出站拦截记录

     出站代理拦截的访问（需求文档 §8.6.7\"可观测\"），保存 7 天，用来排查\"npm install 失败\"一类问题。只含目标与原因，
    不含内容；同一实例、目标、端口与原因在节点上合并（`count`）。租户管理员看本租户全部；其他成员看自己的实例，
    项目管理员另看所管理项目中的实例。按最近一次出现倒序，游标分页。错误码：`NOT_FOUND`（租户）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        instance_id (Union[Unset, str]):
        host (Union[Unset, str]):
        since (Union[Unset, datetime.datetime]):  Example: 2026-10-01T00:00:00Z.
        until (Union[Unset, datetime.datetime]):  Example: 2026-10-13T00:00:00Z.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressBlockList, ErrorBody]
     """


    return sync_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
instance_id=instance_id,
host=host,
since=since,
until=until,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    instance_id: Union[Unset, str] = UNSET,
    host: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressBlockList, ErrorBody]]:
    r""" 出站拦截记录

     出站代理拦截的访问（需求文档 §8.6.7\"可观测\"），保存 7 天，用来排查\"npm install 失败\"一类问题。只含目标与原因，
    不含内容；同一实例、目标、端口与原因在节点上合并（`count`）。租户管理员看本租户全部；其他成员看自己的实例，
    项目管理员另看所管理项目中的实例。按最近一次出现倒序，游标分页。错误码：`NOT_FOUND`（租户）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        instance_id (Union[Unset, str]):
        host (Union[Unset, str]):
        since (Union[Unset, datetime.datetime]):  Example: 2026-10-01T00:00:00Z.
        until (Union[Unset, datetime.datetime]):  Example: 2026-10-13T00:00:00Z.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressBlockList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
instance_id=instance_id,
host=host,
since=since,
until=until,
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
    instance_id: Union[Unset, str] = UNSET,
    host: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressBlockList, ErrorBody]]:
    r""" 出站拦截记录

     出站代理拦截的访问（需求文档 §8.6.7\"可观测\"），保存 7 天，用来排查\"npm install 失败\"一类问题。只含目标与原因，
    不含内容；同一实例、目标、端口与原因在节点上合并（`count`）。租户管理员看本租户全部；其他成员看自己的实例，
    项目管理员另看所管理项目中的实例。按最近一次出现倒序，游标分页。错误码：`NOT_FOUND`（租户）、`INVALID_ARGUMENT`。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        instance_id (Union[Unset, str]):
        host (Union[Unset, str]):
        since (Union[Unset, datetime.datetime]):  Example: 2026-10-01T00:00:00Z.
        until (Union[Unset, datetime.datetime]):  Example: 2026-10-13T00:00:00Z.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressBlockList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
instance_id=instance_id,
host=host,
since=since,
until=until,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
