from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_plugin_version import AgentPluginVersion
from ...models.error_body import ErrorBody
from ...models.git_package_source import GitPackageSource
from ...types import UNSET, Response, Unset


def _get_kwargs(
    plugin: str,
    *,
    body: GitPackageSource,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/agent-plugins/{plugin}/versions".format(plugin=plugin,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AgentPluginVersion, ErrorBody]]:
    if response.status_code == 201:
        response_201 = AgentPluginVersion.from_dict(response.json())



        return response_201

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

    if response.status_code == 413:
        response_413 = ErrorBody.from_dict(response.json())



        return response_413

    if response.status_code == 502:
        response_502 = ErrorBody.from_dict(response.json())



        return response_502

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[AgentPluginVersion, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: GitPackageSource,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[AgentPluginVersion, ErrorBody]]:
    """ 新增Agent 插件版本

     租户管理员。平台解析插件清单（Claude Code 为 `.claude-plugin/plugin.json`，Codex 为 `.codex-
    plugin/plugin.json`），返回审查摘要
    （命令、子 Agent、钩子及其命令、Skill、MCP Server、需要的环境变量与远程域名）；新版本在 `approveAgentPluginVersion` 之前不会下发。
    包为 zip（上限 10 MB，解压后不超过 50 MB、5000 个文件，不能含绝对路径、`..`、符号链接）；也可以提交 JSON 的 Git 来源
    （只支持 HTTPS；`ref` 为分支或标签，或用 `commit` 固定提交；`path` 为仓库内子目录；私有仓库用 `secret_id` 引用平台密钥作为
    访问令牌）。平台在登记时拉取并保存内容、计算 SHA-256，实例同步时只从平台取包。Git 地址不能指向内网、回环或云元数据地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（不是该 Agent
    的插件）、`PAYLOAD_TOO_LARGE`、`UNAVAILABLE`。

    Args:
        plugin (str):  Example: plg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (GitPackageSource):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentPluginVersion, ErrorBody]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: GitPackageSource,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[AgentPluginVersion, ErrorBody]]:
    """ 新增Agent 插件版本

     租户管理员。平台解析插件清单（Claude Code 为 `.claude-plugin/plugin.json`，Codex 为 `.codex-
    plugin/plugin.json`），返回审查摘要
    （命令、子 Agent、钩子及其命令、Skill、MCP Server、需要的环境变量与远程域名）；新版本在 `approveAgentPluginVersion` 之前不会下发。
    包为 zip（上限 10 MB，解压后不超过 50 MB、5000 个文件，不能含绝对路径、`..`、符号链接）；也可以提交 JSON 的 Git 来源
    （只支持 HTTPS；`ref` 为分支或标签，或用 `commit` 固定提交；`path` 为仓库内子目录；私有仓库用 `secret_id` 引用平台密钥作为
    访问令牌）。平台在登记时拉取并保存内容、计算 SHA-256，实例同步时只从平台取包。Git 地址不能指向内网、回环或云元数据地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（不是该 Agent
    的插件）、`PAYLOAD_TOO_LARGE`、`UNAVAILABLE`。

    Args:
        plugin (str):  Example: plg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (GitPackageSource):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentPluginVersion, ErrorBody]
     """


    return sync_detailed(
        plugin=plugin,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: GitPackageSource,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[AgentPluginVersion, ErrorBody]]:
    """ 新增Agent 插件版本

     租户管理员。平台解析插件清单（Claude Code 为 `.claude-plugin/plugin.json`，Codex 为 `.codex-
    plugin/plugin.json`），返回审查摘要
    （命令、子 Agent、钩子及其命令、Skill、MCP Server、需要的环境变量与远程域名）；新版本在 `approveAgentPluginVersion` 之前不会下发。
    包为 zip（上限 10 MB，解压后不超过 50 MB、5000 个文件，不能含绝对路径、`..`、符号链接）；也可以提交 JSON 的 Git 来源
    （只支持 HTTPS；`ref` 为分支或标签，或用 `commit` 固定提交；`path` 为仓库内子目录；私有仓库用 `secret_id` 引用平台密钥作为
    访问令牌）。平台在登记时拉取并保存内容、计算 SHA-256，实例同步时只从平台取包。Git 地址不能指向内网、回环或云元数据地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（不是该 Agent
    的插件）、`PAYLOAD_TOO_LARGE`、`UNAVAILABLE`。

    Args:
        plugin (str):  Example: plg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (GitPackageSource):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentPluginVersion, ErrorBody]]
     """


    kwargs = _get_kwargs(
        plugin=plugin,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    plugin: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: GitPackageSource,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[AgentPluginVersion, ErrorBody]]:
    """ 新增Agent 插件版本

     租户管理员。平台解析插件清单（Claude Code 为 `.claude-plugin/plugin.json`，Codex 为 `.codex-
    plugin/plugin.json`），返回审查摘要
    （命令、子 Agent、钩子及其命令、Skill、MCP Server、需要的环境变量与远程域名）；新版本在 `approveAgentPluginVersion` 之前不会下发。
    包为 zip（上限 10 MB，解压后不超过 50 MB、5000 个文件，不能含绝对路径、`..`、符号链接）；也可以提交 JSON 的 Git 来源
    （只支持 HTTPS；`ref` 为分支或标签，或用 `commit` 固定提交；`path` 为仓库内子目录；私有仓库用 `secret_id` 引用平台密钥作为
    访问令牌）。平台在登记时拉取并保存内容、计算 SHA-256，实例同步时只从平台取包。Git 地址不能指向内网、回环或云元数据地址。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（不是该 Agent
    的插件）、`PAYLOAD_TOO_LARGE`、`UNAVAILABLE`。

    Args:
        plugin (str):  Example: plg_01j9z3k6x8q2w5e7r9t1y3u5i7.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (GitPackageSource):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentPluginVersion, ErrorBody]
     """


    return (await asyncio_detailed(
        plugin=plugin,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
