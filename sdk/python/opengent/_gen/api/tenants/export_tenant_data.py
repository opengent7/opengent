import datetime
from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx
from dateutil.parser import isoparse

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    *,
    from_: Union[Unset, datetime.datetime] = UNSET,
    to: Union[Unset, datetime.datetime] = UNSET,

) -> dict[str, Any]:
    

    

    params: dict[str, Any] = {}

    json_from_: Union[Unset, str] = UNSET
    if not isinstance(from_, Unset):
        json_from_ = from_.isoformat()
    params["from"] = json_from_

    json_to: Union[Unset, str] = UNSET
    if not isinstance(to, Unset):
        json_to = to.isoformat()
    params["to"] = json_to


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/tenants/{tenant}/export".format(tenant=tenant,),
        "params": params,
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[ErrorBody]:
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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[ErrorBody]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.datetime] = UNSET,
    to: Union[Unset, datetime.datetime] = UNSET,

) -> Response[ErrorBody]:
    """ 导出租户数据

     租户管理员或超级管理员（需求文档 §6.8.2，P1）。返回 ZIP，包含 `members.csv`（成员列表）、`projects.csv`、`instances.csv`
    （实例元数据，不含密钥）、`audit_logs.csv`（`from` 到 `to` 的审计日志，默认最近 90 天，最长 366 天，最多 50 万条，超出时
    `manifest.json` 中 `audit_truncated` 为 true）与 `manifest.json`。Workspace 文件由成员自行下载。导出写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        from_ (Union[Unset, datetime.datetime]):
        to (Union[Unset, datetime.datetime]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorBody]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
from_=from_,
to=to,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.datetime] = UNSET,
    to: Union[Unset, datetime.datetime] = UNSET,

) -> Optional[ErrorBody]:
    """ 导出租户数据

     租户管理员或超级管理员（需求文档 §6.8.2，P1）。返回 ZIP，包含 `members.csv`（成员列表）、`projects.csv`、`instances.csv`
    （实例元数据，不含密钥）、`audit_logs.csv`（`from` 到 `to` 的审计日志，默认最近 90 天，最长 366 天，最多 50 万条，超出时
    `manifest.json` 中 `audit_truncated` 为 true）与 `manifest.json`。Workspace 文件由成员自行下载。导出写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        from_ (Union[Unset, datetime.datetime]):
        to (Union[Unset, datetime.datetime]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorBody
     """


    return sync_detailed(
        tenant=tenant,
client=client,
from_=from_,
to=to,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.datetime] = UNSET,
    to: Union[Unset, datetime.datetime] = UNSET,

) -> Response[ErrorBody]:
    """ 导出租户数据

     租户管理员或超级管理员（需求文档 §6.8.2，P1）。返回 ZIP，包含 `members.csv`（成员列表）、`projects.csv`、`instances.csv`
    （实例元数据，不含密钥）、`audit_logs.csv`（`from` 到 `to` 的审计日志，默认最近 90 天，最长 366 天，最多 50 万条，超出时
    `manifest.json` 中 `audit_truncated` 为 true）与 `manifest.json`。Workspace 文件由成员自行下载。导出写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        from_ (Union[Unset, datetime.datetime]):
        to (Union[Unset, datetime.datetime]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[ErrorBody]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
from_=from_,
to=to,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    from_: Union[Unset, datetime.datetime] = UNSET,
    to: Union[Unset, datetime.datetime] = UNSET,

) -> Optional[ErrorBody]:
    """ 导出租户数据

     租户管理员或超级管理员（需求文档 §6.8.2，P1）。返回 ZIP，包含 `members.csv`（成员列表）、`projects.csv`、`instances.csv`
    （实例元数据，不含密钥）、`audit_logs.csv`（`from` 到 `to` 的审计日志，默认最近 90 天，最长 366 天，最多 50 万条，超出时
    `manifest.json` 中 `audit_truncated` 为 true）与 `manifest.json`。Workspace 文件由成员自行下载。导出写审计。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        from_ (Union[Unset, datetime.datetime]):
        to (Union[Unset, datetime.datetime]):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        ErrorBody
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,
from_=from_,
to=to,

    )).parsed
