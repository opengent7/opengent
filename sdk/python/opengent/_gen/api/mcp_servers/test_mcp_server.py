from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.mcp_server_test_result import McpServerTestResult
from ...types import UNSET, Response, Unset


def _get_kwargs(
    mcp_server: str,
    *,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/mcp-servers/{mcp_server}:test".format(mcp_server=mcp_server,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, McpServerTestResult]]:
    if response.status_code == 200:
        response_200 = McpServerTestResult.from_dict(response.json())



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

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, McpServerTestResult]]:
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, McpServerTestResult]]:
    """ 测试远程 MCP Server 连通性

     能维护该 MCP Server 的管理员（租户公用由租户管理员，项目自用由租户管理员或该项目管理员，D-126）。
    测试经 Gateway 代换监听的内部 mTLS 端点执行，控制面不持有上游凭据；引用的密钥只在 Gateway 内存中解密，
    向远程地址发送只读连通性探测（`streamable_http` 发送只读 JSON-RPC `initialize` 探测，`sse` 发送 `GET` 握手探测，
    10 秒超时，不跟随重定向，拒绝私有地址 / 回环 / 链路本地 / 云元数据地址与 DNS 重绑定）。
    响应正文限量丢弃，不解析、不保存、不回显。测试失败也返回 `200`（`ok: false` 与 `error_class`）。
    仅支持 `kind=remote` 的 MCP Server，`stdio` 返回 `INVALID_ARGUMENT`。写审计 `testMcpServer`。
    部署未配置 Gateway 代换监听或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, McpServerTestResult]]
     """


    kwargs = _get_kwargs(
        mcp_server=mcp_server,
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, McpServerTestResult]]:
    """ 测试远程 MCP Server 连通性

     能维护该 MCP Server 的管理员（租户公用由租户管理员，项目自用由租户管理员或该项目管理员，D-126）。
    测试经 Gateway 代换监听的内部 mTLS 端点执行，控制面不持有上游凭据；引用的密钥只在 Gateway 内存中解密，
    向远程地址发送只读连通性探测（`streamable_http` 发送只读 JSON-RPC `initialize` 探测，`sse` 发送 `GET` 握手探测，
    10 秒超时，不跟随重定向，拒绝私有地址 / 回环 / 链路本地 / 云元数据地址与 DNS 重绑定）。
    响应正文限量丢弃，不解析、不保存、不回显。测试失败也返回 `200`（`ok: false` 与 `error_class`）。
    仅支持 `kind=remote` 的 MCP Server，`stdio` 返回 `INVALID_ARGUMENT`。写审计 `testMcpServer`。
    部署未配置 Gateway 代换监听或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, McpServerTestResult]
     """


    return sync_detailed(
        mcp_server=mcp_server,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    mcp_server: str,
    *,
    client: Union[AuthenticatedClient, Client],
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, McpServerTestResult]]:
    """ 测试远程 MCP Server 连通性

     能维护该 MCP Server 的管理员（租户公用由租户管理员，项目自用由租户管理员或该项目管理员，D-126）。
    测试经 Gateway 代换监听的内部 mTLS 端点执行，控制面不持有上游凭据；引用的密钥只在 Gateway 内存中解密，
    向远程地址发送只读连通性探测（`streamable_http` 发送只读 JSON-RPC `initialize` 探测，`sse` 发送 `GET` 握手探测，
    10 秒超时，不跟随重定向，拒绝私有地址 / 回环 / 链路本地 / 云元数据地址与 DNS 重绑定）。
    响应正文限量丢弃，不解析、不保存、不回显。测试失败也返回 `200`（`ok: false` 与 `error_class`）。
    仅支持 `kind=remote` 的 MCP Server，`stdio` 返回 `INVALID_ARGUMENT`。写审计 `testMcpServer`。
    部署未配置 Gateway 代换监听或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, McpServerTestResult]]
     """


    kwargs = _get_kwargs(
        mcp_server=mcp_server,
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
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, McpServerTestResult]]:
    """ 测试远程 MCP Server 连通性

     能维护该 MCP Server 的管理员（租户公用由租户管理员，项目自用由租户管理员或该项目管理员，D-126）。
    测试经 Gateway 代换监听的内部 mTLS 端点执行，控制面不持有上游凭据；引用的密钥只在 Gateway 内存中解密，
    向远程地址发送只读连通性探测（`streamable_http` 发送只读 JSON-RPC `initialize` 探测，`sse` 发送 `GET` 握手探测，
    10 秒超时，不跟随重定向，拒绝私有地址 / 回环 / 链路本地 / 云元数据地址与 DNS 重绑定）。
    响应正文限量丢弃，不解析、不保存、不回显。测试失败也返回 `200`（`ok: false` 与 `error_class`）。
    仅支持 `kind=remote` 的 MCP Server，`stdio` 返回 `INVALID_ARGUMENT`。写审计 `testMcpServer`。
    部署未配置 Gateway 代换监听或 Gateway 不可达时返回 `UNAVAILABLE`。
    错误码：`INVALID_ARGUMENT`、`PERMISSION_DENIED`、`NOT_FOUND`、`UNAVAILABLE`。

    Args:
        mcp_server (str):  Example: mcp_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, McpServerTestResult]
     """


    return (await asyncio_detailed(
        mcp_server=mcp_server,
client=client,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
