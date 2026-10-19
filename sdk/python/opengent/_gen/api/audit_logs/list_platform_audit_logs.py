import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.audit_log_list import AuditLogList
from ...models.error_body import ErrorBody
from ...models.list_platform_audit_logs_result import ListPlatformAuditLogsResult
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    tenant_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    actor_id: Union[Unset, str] = UNSET,
    action: Union[Unset, str] = UNSET,
    resource_type: Union[Unset, str] = UNSET,
    resource_id: Union[Unset, str] = UNSET,
    result: Union[Unset, ListPlatformAuditLogsResult] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    params["tenant_id"] = tenant_id

    params["page_size"] = page_size

    params["page_token"] = page_token

    json_since: Union[Unset, str] = UNSET
    if not isinstance(since, Unset):
        json_since = since.isoformat()
    params["since"] = json_since

    json_until: Union[Unset, str] = UNSET
    if not isinstance(until, Unset):
        json_until = until.isoformat()
    params["until"] = json_until

    params["actor_id"] = actor_id

    params["action"] = action

    params["resource_type"] = resource_type

    params["resource_id"] = resource_id

    json_result: Union[Unset, str] = UNSET
    if not isinstance(result, Unset):
        json_result = result.value

    params["result"] = json_result


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/audit-logs",
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AuditLogList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = AuditLogList.from_dict(response.json())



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

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[AuditLogList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    tenant_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    actor_id: Union[Unset, str] = UNSET,
    action: Union[Unset, str] = UNSET,
    resource_type: Union[Unset, str] = UNSET,
    resource_id: Union[Unset, str] = UNSET,
    result: Union[Unset, ListPlatformAuditLogsResult] = UNSET,

) -> Response[Union[AuditLogList, ErrorBody]]:
    """ 跨租户审计日志

     超级管理员跨租户查询审计日志（需求文档 §10.2.14），可按租户筛选；不属于任何租户的记录（如登录失败）只在这里可见。
    每次查询本身写入审计（指定租户时记在该租户下）。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        since (Union[Unset, datetime.datetime]):  Example: 2026-10-01T00:00:00Z.
        until (Union[Unset, datetime.datetime]):  Example: 2026-10-13T00:00:00Z.
        actor_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        action (Union[Unset, str]):  Example: createInstance.
        resource_type (Union[Unset, str]):  Example: instance.
        resource_id (Union[Unset, str]):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        result (Union[Unset, ListPlatformAuditLogsResult]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AuditLogList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        tenant_id=tenant_id,
page_size=page_size,
page_token=page_token,
since=since,
until=until,
actor_id=actor_id,
action=action,
resource_type=resource_type,
resource_id=resource_id,
result=result,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    tenant_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    actor_id: Union[Unset, str] = UNSET,
    action: Union[Unset, str] = UNSET,
    resource_type: Union[Unset, str] = UNSET,
    resource_id: Union[Unset, str] = UNSET,
    result: Union[Unset, ListPlatformAuditLogsResult] = UNSET,

) -> Optional[Union[AuditLogList, ErrorBody]]:
    """ 跨租户审计日志

     超级管理员跨租户查询审计日志（需求文档 §10.2.14），可按租户筛选；不属于任何租户的记录（如登录失败）只在这里可见。
    每次查询本身写入审计（指定租户时记在该租户下）。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        since (Union[Unset, datetime.datetime]):  Example: 2026-10-01T00:00:00Z.
        until (Union[Unset, datetime.datetime]):  Example: 2026-10-13T00:00:00Z.
        actor_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        action (Union[Unset, str]):  Example: createInstance.
        resource_type (Union[Unset, str]):  Example: instance.
        resource_id (Union[Unset, str]):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        result (Union[Unset, ListPlatformAuditLogsResult]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AuditLogList, ErrorBody]
     """


    return sync_detailed(
        client=client,
tenant_id=tenant_id,
page_size=page_size,
page_token=page_token,
since=since,
until=until,
actor_id=actor_id,
action=action,
resource_type=resource_type,
resource_id=resource_id,
result=result,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    tenant_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    actor_id: Union[Unset, str] = UNSET,
    action: Union[Unset, str] = UNSET,
    resource_type: Union[Unset, str] = UNSET,
    resource_id: Union[Unset, str] = UNSET,
    result: Union[Unset, ListPlatformAuditLogsResult] = UNSET,

) -> Response[Union[AuditLogList, ErrorBody]]:
    """ 跨租户审计日志

     超级管理员跨租户查询审计日志（需求文档 §10.2.14），可按租户筛选；不属于任何租户的记录（如登录失败）只在这里可见。
    每次查询本身写入审计（指定租户时记在该租户下）。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        since (Union[Unset, datetime.datetime]):  Example: 2026-10-01T00:00:00Z.
        until (Union[Unset, datetime.datetime]):  Example: 2026-10-13T00:00:00Z.
        actor_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        action (Union[Unset, str]):  Example: createInstance.
        resource_type (Union[Unset, str]):  Example: instance.
        resource_id (Union[Unset, str]):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        result (Union[Unset, ListPlatformAuditLogsResult]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AuditLogList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        tenant_id=tenant_id,
page_size=page_size,
page_token=page_token,
since=since,
until=until,
actor_id=actor_id,
action=action,
resource_type=resource_type,
resource_id=resource_id,
result=result,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    tenant_id: Union[Unset, str] = UNSET,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    since: Union[Unset, datetime.datetime] = UNSET,
    until: Union[Unset, datetime.datetime] = UNSET,
    actor_id: Union[Unset, str] = UNSET,
    action: Union[Unset, str] = UNSET,
    resource_type: Union[Unset, str] = UNSET,
    resource_id: Union[Unset, str] = UNSET,
    result: Union[Unset, ListPlatformAuditLogsResult] = UNSET,

) -> Optional[Union[AuditLogList, ErrorBody]]:
    """ 跨租户审计日志

     超级管理员跨租户查询审计日志（需求文档 §10.2.14），可按租户筛选；不属于任何租户的记录（如登录失败）只在这里可见。
    每次查询本身写入审计（指定租户时记在该租户下）。错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        tenant_id (Union[Unset, str]):  Example: tnt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        since (Union[Unset, datetime.datetime]):  Example: 2026-10-01T00:00:00Z.
        until (Union[Unset, datetime.datetime]):  Example: 2026-10-13T00:00:00Z.
        actor_id (Union[Unset, str]):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
        action (Union[Unset, str]):  Example: createInstance.
        resource_type (Union[Unset, str]):  Example: instance.
        resource_id (Union[Unset, str]):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        result (Union[Unset, ListPlatformAuditLogsResult]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AuditLogList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
tenant_id=tenant_id,
page_size=page_size,
page_token=page_token,
since=since,
until=until,
actor_id=actor_id,
action=action,
resource_type=resource_type,
resource_id=resource_id,
result=result,

    )).parsed
