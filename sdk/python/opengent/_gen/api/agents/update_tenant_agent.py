from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant_agent import TenantAgent
from ...models.update_tenant_agent_request import UpdateTenantAgentRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    agent: str,
    *,
    body: UpdateTenantAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/tenant-agents/{agent}".format(agent=agent,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantAgent]]:
    if response.status_code == 200:
        response_200 = TenantAgent.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, TenantAgent]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTenantAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, TenantAgent]]:
    """ 启用 / 停用 ACP Agent 或固定版本

     租户管理员（M6 A1）。ACP Agent 可以启用 / 停用并固定版本；内置 Agent 恒为启用，可以固定版本或选择通道（`channel`），只在
    平台的 Agent CLI 来源为 `package` 时影响实例（需求文档 §9.5，plan-execution-runtime.md 6.1）。固定的版本必须已发布（`published`）。
    ACP Agent 已固定的版本被拉黑后对本租户强制失效（`effective_version` 为空），需要重新选择；内置 Agent 退回通道推荐版本。
    变更在实例下次启动时生效。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户、Agent 或版本）、`INVALID_ARGUMENT`（启用 / 停用内置
    Agent、ACP Agent 选择通道、版本未发布）。

    Args:
        agent (str):  Example: qwen-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTenantAgentRequest): 省略的字段不修改。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantAgent]]
     """


    kwargs = _get_kwargs(
        agent=agent,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTenantAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, TenantAgent]]:
    """ 启用 / 停用 ACP Agent 或固定版本

     租户管理员（M6 A1）。ACP Agent 可以启用 / 停用并固定版本；内置 Agent 恒为启用，可以固定版本或选择通道（`channel`），只在
    平台的 Agent CLI 来源为 `package` 时影响实例（需求文档 §9.5，plan-execution-runtime.md 6.1）。固定的版本必须已发布（`published`）。
    ACP Agent 已固定的版本被拉黑后对本租户强制失效（`effective_version` 为空），需要重新选择；内置 Agent 退回通道推荐版本。
    变更在实例下次启动时生效。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户、Agent 或版本）、`INVALID_ARGUMENT`（启用 / 停用内置
    Agent、ACP Agent 选择通道、版本未发布）。

    Args:
        agent (str):  Example: qwen-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTenantAgentRequest): 省略的字段不修改。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantAgent]
     """


    return sync_detailed(
        agent=agent,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTenantAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, TenantAgent]]:
    """ 启用 / 停用 ACP Agent 或固定版本

     租户管理员（M6 A1）。ACP Agent 可以启用 / 停用并固定版本；内置 Agent 恒为启用，可以固定版本或选择通道（`channel`），只在
    平台的 Agent CLI 来源为 `package` 时影响实例（需求文档 §9.5，plan-execution-runtime.md 6.1）。固定的版本必须已发布（`published`）。
    ACP Agent 已固定的版本被拉黑后对本租户强制失效（`effective_version` 为空），需要重新选择；内置 Agent 退回通道推荐版本。
    变更在实例下次启动时生效。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户、Agent 或版本）、`INVALID_ARGUMENT`（启用 / 停用内置
    Agent、ACP Agent 选择通道、版本未发布）。

    Args:
        agent (str):  Example: qwen-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTenantAgentRequest): 省略的字段不修改。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantAgent]]
     """


    kwargs = _get_kwargs(
        agent=agent,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    agent: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: UpdateTenantAgentRequest,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, TenantAgent]]:
    """ 启用 / 停用 ACP Agent 或固定版本

     租户管理员（M6 A1）。ACP Agent 可以启用 / 停用并固定版本；内置 Agent 恒为启用，可以固定版本或选择通道（`channel`），只在
    平台的 Agent CLI 来源为 `package` 时影响实例（需求文档 §9.5，plan-execution-runtime.md 6.1）。固定的版本必须已发布（`published`）。
    ACP Agent 已固定的版本被拉黑后对本租户强制失效（`effective_version` 为空），需要重新选择；内置 Agent 退回通道推荐版本。
    变更在实例下次启动时生效。错误码：`PERMISSION_DENIED`、`NOT_FOUND`（租户、Agent 或版本）、`INVALID_ARGUMENT`（启用 / 停用内置
    Agent、ACP Agent 选择通道、版本未发布）。

    Args:
        agent (str):  Example: qwen-code.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (UpdateTenantAgentRequest): 省略的字段不修改。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantAgent]
     """


    return (await asyncio_detailed(
        agent=agent,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
