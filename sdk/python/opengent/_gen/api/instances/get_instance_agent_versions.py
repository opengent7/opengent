from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.instance_agent_version_choice import InstanceAgentVersionChoice
from ...types import UNSET, Response


def _get_kwargs(
    instance: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/instances/{instance}/agent-versions".format(instance=instance,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, InstanceAgentVersionChoice]]:
    if response.status_code == 200:
        response_200 = InstanceAgentVersionChoice.from_dict(response.json())



        return response_200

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, InstanceAgentVersionChoice]]:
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
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceAgentVersionChoice]]:
    r""" 实例可选的 Agent 版本

     成员选择版本（需求文档 §9.5\"成员选择\"，待确认第 249、321 项）的界面数据：租户是否允许成员选择（`member_version_choice`），
    选择对这个实例是否起作用（`applies`；Agent CLI 来源不是 `package`、Runtime 不支持制品或机器不是 Docker / SSH 时不起作用，
    原因见 `not_applied_reason`），以及每个可以改用制品的内置 Agent（`claude-code`、`codex`）的当前选择、不选择时使用的版本
    （租户的固定版本或通道）与可选版本：已发布（`published`）并与实例下次启动使用的 Runtime 版本（有待生效的 Runtime 版本时取它）
    兼容的版本，按创建时间倒序，`ready` 表示已有就绪的制品。租户没有打开 `member_version_choice` 时 `agents` 为空。
    所有者、所在项目的项目管理员与租户管理员可以读取，其他人 `NOT_FOUND`。错误码：`NOT_FOUND`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceAgentVersionChoice]]
     """


    kwargs = _get_kwargs(
        instance=instance,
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
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceAgentVersionChoice]]:
    r""" 实例可选的 Agent 版本

     成员选择版本（需求文档 §9.5\"成员选择\"，待确认第 249、321 项）的界面数据：租户是否允许成员选择（`member_version_choice`），
    选择对这个实例是否起作用（`applies`；Agent CLI 来源不是 `package`、Runtime 不支持制品或机器不是 Docker / SSH 时不起作用，
    原因见 `not_applied_reason`），以及每个可以改用制品的内置 Agent（`claude-code`、`codex`）的当前选择、不选择时使用的版本
    （租户的固定版本或通道）与可选版本：已发布（`published`）并与实例下次启动使用的 Runtime 版本（有待生效的 Runtime 版本时取它）
    兼容的版本，按创建时间倒序，`ready` 表示已有就绪的制品。租户没有打开 `member_version_choice` 时 `agents` 为空。
    所有者、所在项目的项目管理员与租户管理员可以读取，其他人 `NOT_FOUND`。错误码：`NOT_FOUND`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceAgentVersionChoice]
     """


    return sync_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    instance: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, InstanceAgentVersionChoice]]:
    r""" 实例可选的 Agent 版本

     成员选择版本（需求文档 §9.5\"成员选择\"，待确认第 249、321 项）的界面数据：租户是否允许成员选择（`member_version_choice`），
    选择对这个实例是否起作用（`applies`；Agent CLI 来源不是 `package`、Runtime 不支持制品或机器不是 Docker / SSH 时不起作用，
    原因见 `not_applied_reason`），以及每个可以改用制品的内置 Agent（`claude-code`、`codex`）的当前选择、不选择时使用的版本
    （租户的固定版本或通道）与可选版本：已发布（`published`）并与实例下次启动使用的 Runtime 版本（有待生效的 Runtime 版本时取它）
    兼容的版本，按创建时间倒序，`ready` 表示已有就绪的制品。租户没有打开 `member_version_choice` 时 `agents` 为空。
    所有者、所在项目的项目管理员与租户管理员可以读取，其他人 `NOT_FOUND`。错误码：`NOT_FOUND`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, InstanceAgentVersionChoice]]
     """


    kwargs = _get_kwargs(
        instance=instance,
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
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, InstanceAgentVersionChoice]]:
    r""" 实例可选的 Agent 版本

     成员选择版本（需求文档 §9.5\"成员选择\"，待确认第 249、321 项）的界面数据：租户是否允许成员选择（`member_version_choice`），
    选择对这个实例是否起作用（`applies`；Agent CLI 来源不是 `package`、Runtime 不支持制品或机器不是 Docker / SSH 时不起作用，
    原因见 `not_applied_reason`），以及每个可以改用制品的内置 Agent（`claude-code`、`codex`）的当前选择、不选择时使用的版本
    （租户的固定版本或通道）与可选版本：已发布（`published`）并与实例下次启动使用的 Runtime 版本（有待生效的 Runtime 版本时取它）
    兼容的版本，按创建时间倒序，`ready` 表示已有就绪的制品。租户没有打开 `member_version_choice` 时 `agents` 为空。
    所有者、所在项目的项目管理员与租户管理员可以读取，其他人 `NOT_FOUND`。错误码：`NOT_FOUND`。

    Args:
        instance (str):  Example: ins_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, InstanceAgentVersionChoice]
     """


    return (await asyncio_detailed(
        instance=instance,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
