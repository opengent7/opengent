from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.list_tenant_agents_response_200 import ListTenantAgentsResponse200
from ...types import UNSET, Response


def _get_kwargs(
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/tenant-agents",
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, ListTenantAgentsResponse200]]:
    if response.status_code == 200:
        response_200 = ListTenantAgentsResponse200.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, ListTenantAgentsResponse200]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ListTenantAgentsResponse200]]:
    """ 租户的 Agent 启用与固定版本

     租户管理员（M6 A1，D-074）。返回目录中全部 Agent 在本租户的启用状态、固定版本与实际使用的版本。
    内置 Agent 恒为启用；ACP Agent 默认未启用，启用后在实例下次启动时生效。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListTenantAgentsResponse200]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ListTenantAgentsResponse200]]:
    """ 租户的 Agent 启用与固定版本

     租户管理员（M6 A1，D-074）。返回目录中全部 Agent 在本租户的启用状态、固定版本与实际使用的版本。
    内置 Agent 恒为启用；ACP Agent 默认未启用，启用后在实例下次启动时生效。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListTenantAgentsResponse200]
     """


    return sync_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, ListTenantAgentsResponse200]]:
    """ 租户的 Agent 启用与固定版本

     租户管理员（M6 A1，D-074）。返回目录中全部 Agent 在本租户的启用状态、固定版本与实际使用的版本。
    内置 Agent 恒为启用；ACP Agent 默认未启用，启用后在实例下次启动时生效。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, ListTenantAgentsResponse200]]
     """


    kwargs = _get_kwargs(
        x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, ListTenantAgentsResponse200]]:
    """ 租户的 Agent 启用与固定版本

     租户管理员（M6 A1，D-074）。返回目录中全部 Agent 在本租户的启用状态、固定版本与实际使用的版本。
    内置 Agent 恒为启用；ACP Agent 默认未启用，启用后在实例下次启动时生效。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户）。

    Args:
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, ListTenantAgentsResponse200]
     """


    return (await asyncio_detailed(
        client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
