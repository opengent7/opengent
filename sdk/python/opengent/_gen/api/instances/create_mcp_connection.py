from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.create_mcp_connection_request import CreateMcpConnectionRequest
from ...models.error_body import ErrorBody
from ...models.mcp_connection import McpConnection
from ...types import UNSET, Response


def _get_kwargs(
    instance: str,
    *,
    body: CreateMcpConnectionRequest,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/instances/{instance}:mcp-connection".format(instance=instance,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, McpConnection]]:
    if response.status_code == 200:
        response_200 = McpConnection.from_dict(response.json())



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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, McpConnection]]:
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
    body: CreateMcpConnectionRequest,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, McpConnection]]:
    r""" 生成 MCP 连接

     本接口返回仅展示一次的凭据，不缓存或重放响应。
    M6 M（D-073）：把实例作为 MCP 端点供外部 Agent 使用。只有实例所有者可以调用，服务账号与个人 API Token 不能调用
    （`PERMISSION_DENIED`）；租户安全策略 `allow_mcp_endpoint` 关闭时返回
    `PERMISSION_DENIED`（`details.reason=mcp_endpoint_disabled`）；
    实例的 Runtime 未声明 `mcp_assertion` 时返回 `INVALID_STATE`（`details.reason=runtime_unsupported`）。
    返回一次性的 MCP 连接断言（2 分钟）。客户端带平台凭据向 `exchange_url` 提交 `{\"assertion\": …}`，T3 返回 `mcp-client`
    会话令牌（默认 30 天，可在客户端吊销）。外部 MCP 客户端访问 `mcp_url` 时带两个请求头：`X-OpenGent-Authorization: Bearer
    <个人 API Token>`（`write` 范围）与 `Authorization: Bearer <mcp-client 令牌>`。断言只出现在响应中，不写日志与审计。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`INVALID
    _STATE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateMcpConnectionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, McpConnection]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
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
    body: CreateMcpConnectionRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, McpConnection]]:
    r""" 生成 MCP 连接

     本接口返回仅展示一次的凭据，不缓存或重放响应。
    M6 M（D-073）：把实例作为 MCP 端点供外部 Agent 使用。只有实例所有者可以调用，服务账号与个人 API Token 不能调用
    （`PERMISSION_DENIED`）；租户安全策略 `allow_mcp_endpoint` 关闭时返回
    `PERMISSION_DENIED`（`details.reason=mcp_endpoint_disabled`）；
    实例的 Runtime 未声明 `mcp_assertion` 时返回 `INVALID_STATE`（`details.reason=runtime_unsupported`）。
    返回一次性的 MCP 连接断言（2 分钟）。客户端带平台凭据向 `exchange_url` 提交 `{\"assertion\": …}`，T3 返回 `mcp-client`
    会话令牌（默认 30 天，可在客户端吊销）。外部 MCP 客户端访问 `mcp_url` 时带两个请求头：`X-OpenGent-Authorization: Bearer
    <个人 API Token>`（`write` 范围）与 `Authorization: Bearer <mcp-client 令牌>`。断言只出现在响应中，不写日志与审计。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`INVALID
    _STATE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateMcpConnectionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, McpConnection]
     """


    return sync_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: CreateMcpConnectionRequest,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, McpConnection]]:
    r""" 生成 MCP 连接

     本接口返回仅展示一次的凭据，不缓存或重放响应。
    M6 M（D-073）：把实例作为 MCP 端点供外部 Agent 使用。只有实例所有者可以调用，服务账号与个人 API Token 不能调用
    （`PERMISSION_DENIED`）；租户安全策略 `allow_mcp_endpoint` 关闭时返回
    `PERMISSION_DENIED`（`details.reason=mcp_endpoint_disabled`）；
    实例的 Runtime 未声明 `mcp_assertion` 时返回 `INVALID_STATE`（`details.reason=runtime_unsupported`）。
    返回一次性的 MCP 连接断言（2 分钟）。客户端带平台凭据向 `exchange_url` 提交 `{\"assertion\": …}`，T3 返回 `mcp-client`
    会话令牌（默认 30 天，可在客户端吊销）。外部 MCP 客户端访问 `mcp_url` 时带两个请求头：`X-OpenGent-Authorization: Bearer
    <个人 API Token>`（`write` 范围）与 `Authorization: Bearer <mcp-client 令牌>`。断言只出现在响应中，不写日志与审计。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`INVALID
    _STATE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateMcpConnectionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, McpConnection]]
     """


    kwargs = _get_kwargs(
        instance=instance,
body=body,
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
    body: CreateMcpConnectionRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, McpConnection]]:
    r""" 生成 MCP 连接

     本接口返回仅展示一次的凭据，不缓存或重放响应。
    M6 M（D-073）：把实例作为 MCP 端点供外部 Agent 使用。只有实例所有者可以调用，服务账号与个人 API Token 不能调用
    （`PERMISSION_DENIED`）；租户安全策略 `allow_mcp_endpoint` 关闭时返回
    `PERMISSION_DENIED`（`details.reason=mcp_endpoint_disabled`）；
    实例的 Runtime 未声明 `mcp_assertion` 时返回 `INVALID_STATE`（`details.reason=runtime_unsupported`）。
    返回一次性的 MCP 连接断言（2 分钟）。客户端带平台凭据向 `exchange_url` 提交 `{\"assertion\": …}`，T3 返回 `mcp-client`
    会话令牌（默认 30 天，可在客户端吊销）。外部 MCP 客户端访问 `mcp_url` 时带两个请求头：`X-OpenGent-Authorization: Bearer
    <个人 API Token>`（`write` 范围）与 `Authorization: Bearer <mcp-client 令牌>`。断言只出现在响应中，不写日志与审计。
    错误码：`NOT_FOUND`、`PERMISSION_DENIED`、`INVALID_ARGUMENT`、`INSTANCE_WAKING`、`INSTANCE_STOPPED`、`INVALID
    _STATE`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        body (CreateMcpConnectionRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, McpConnection]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
