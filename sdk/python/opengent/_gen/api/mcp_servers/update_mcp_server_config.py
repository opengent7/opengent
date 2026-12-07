from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.mcp_server import McpServer
from ...models.update_mcp_server_config_request import UpdateMcpServerConfigRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    mcp_server: str,
    *,
    body: UpdateMcpServerConfigRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/mcp-servers/{mcp_server}/config".format(mcp_server=mcp_server,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, McpServer]]:
    if response.status_code == 200:
        response_200 = McpServer.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, McpServer]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMcpServerConfigRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, McpServer]]:
    """ 按配置版本乐观锁修改 MCP Server 配置

     与 `updateMcpServer` 同权限，要求必填 `expected_config_version` 并在事务行锁内原子校验当前 `config_version`（版本不匹配返回 `409
    CONFLICT`）。
    作为新增专用端点，滚动升级期间旧版控制面直接返回 `404` 而不会静默丢弃版本前置条件，杜绝旧编辑窗口覆盖并发配置变更或还原已移除认证头（D-126）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateMcpServerConfigRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, McpServer]]
     """


    kwargs = _get_kwargs(
        mcp_server=mcp_server,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMcpServerConfigRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, McpServer]]:
    """ 按配置版本乐观锁修改 MCP Server 配置

     与 `updateMcpServer` 同权限，要求必填 `expected_config_version` 并在事务行锁内原子校验当前 `config_version`（版本不匹配返回 `409
    CONFLICT`）。
    作为新增专用端点，滚动升级期间旧版控制面直接返回 `404` 而不会静默丢弃版本前置条件，杜绝旧编辑窗口覆盖并发配置变更或还原已移除认证头（D-126）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateMcpServerConfigRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, McpServer]
     """


    return sync_detailed(
        mcp_server=mcp_server,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMcpServerConfigRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, McpServer]]:
    """ 按配置版本乐观锁修改 MCP Server 配置

     与 `updateMcpServer` 同权限，要求必填 `expected_config_version` 并在事务行锁内原子校验当前 `config_version`（版本不匹配返回 `409
    CONFLICT`）。
    作为新增专用端点，滚动升级期间旧版控制面直接返回 `404` 而不会静默丢弃版本前置条件，杜绝旧编辑窗口覆盖并发配置变更或还原已移除认证头（D-126）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateMcpServerConfigRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, McpServer]]
     """


    kwargs = _get_kwargs(
        mcp_server=mcp_server,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateMcpServerConfigRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, McpServer]]:
    """ 按配置版本乐观锁修改 MCP Server 配置

     与 `updateMcpServer` 同权限，要求必填 `expected_config_version` 并在事务行锁内原子校验当前 `config_version`（版本不匹配返回 `409
    CONFLICT`）。
    作为新增专用端点，滚动升级期间旧版控制面直接返回 `404` 而不会静默丢弃版本前置条件，杜绝旧编辑窗口覆盖并发配置变更或还原已移除认证头（D-126）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateMcpServerConfigRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, McpServer]
     """


    return (await asyncio_detailed(
        mcp_server=mcp_server,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
