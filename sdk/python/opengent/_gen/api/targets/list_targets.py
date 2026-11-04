from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_targets_response_200 import ListTargetsResponse200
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
        "url": "/targets",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ListTargetsResponse200]]:
    if response.status_code == 200:
        response_200 = ListTargetsResponse200.from_dict(response.json())



        return response_200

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ListTargetsResponse200]]:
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

) -> Response[Union[ErrorBody, ListTargetsResponse200]]:
    """ 机器列表

     租户管理员看到全部机器；其他成员只看到所属项目可用的机器（租户共享 + 指定给该项目，需求文档 §6.8.7）以及自己接入的 SSH 机器。
    指定 `project_id` 时只返回该项目可用的机器。租户安全策略 `targets_require_project_membership` 开启时，不属于任何项目的
    成员得到空列表（第 198 项）。错误码：`NOT_FOUND`（项目）。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListTargetsResponse200]]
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

) -> Optional[Union[ErrorBody, ListTargetsResponse200]]:
    """ 机器列表

     租户管理员看到全部机器；其他成员只看到所属项目可用的机器（租户共享 + 指定给该项目，需求文档 §6.8.7）以及自己接入的 SSH 机器。
    指定 `project_id` 时只返回该项目可用的机器。租户安全策略 `targets_require_project_membership` 开启时，不属于任何项目的
    成员得到空列表（第 198 项）。错误码：`NOT_FOUND`（项目）。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListTargetsResponse200]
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

) -> Response[Union[ErrorBody, ListTargetsResponse200]]:
    """ 机器列表

     租户管理员看到全部机器；其他成员只看到所属项目可用的机器（租户共享 + 指定给该项目，需求文档 §6.8.7）以及自己接入的 SSH 机器。
    指定 `project_id` 时只返回该项目可用的机器。租户安全策略 `targets_require_project_membership` 开启时，不属于任何项目的
    成员得到空列表（第 198 项）。错误码：`NOT_FOUND`（项目）。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListTargetsResponse200]]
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

) -> Optional[Union[ErrorBody, ListTargetsResponse200]]:
    """ 机器列表

     租户管理员看到全部机器；其他成员只看到所属项目可用的机器（租户共享 + 指定给该项目，需求文档 §6.8.7）以及自己接入的 SSH 机器。
    指定 `project_id` 时只返回该项目可用的机器。租户安全策略 `targets_require_project_membership` 开启时，不属于任何项目的
    成员得到空列表（第 198 项）。错误码：`NOT_FOUND`（项目）。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListTargetsResponse200]
     """


    return (await asyncio_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
