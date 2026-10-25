from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.agent_package_settings import AgentPackageSettings
from ...models.error_body import ErrorBody
from ...types import UNSET, Response


def _get_kwargs(
    
) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/platform/agent-package-settings",
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[AgentPackageSettings, ErrorBody]]:
    if response.status_code == 200:
        response_200 = AgentPackageSettings.from_dict(response.json())



        return response_200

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[AgentPackageSettings, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[AgentPackageSettings, ErrorBody]]:
    """ Agent 制品设置

     超级管理员（需求文档 §9.7，plan-execution-runtime.md 6.1）。`cli_source`：`image`（默认）沿用 Runtime 镜像预装的 Agent CLI；
    `package` 在实例启动、唤醒、重启时按租户的固定版本或通道解析内置 Agent（Claude Code、Codex）的版本，把就绪的制品只读挂载进
    实例（Docker 与 SSH 机器上，且实例的 Runtime 版本声明了 `agent-packages`；Kubernetes 与沙箱平台总是使用镜像中的 CLI）；任何一步不满足都使用镜像中的
    CLI 并发出
    `instance.warning`（`code=agent_package_unavailable`；这个 Agent 没有任何发布版本且租户没有固定版本时静默使用镜像 CLI，不提示），
    不阻止启动。`auto_fetch_on_publish`：发布版本时还没有就绪制品的平台自动拉取。`effective` 为 false 表示开关为 `package`
    却不起作用，`ineffective_reason` 给出原因（`object_storage_not_configured`：部署没有配置对象存储，所有实例使用镜像中的 CLI）。
    其余开关（待确认第 243、248、250–252、262 项，默认值保持原行为）：`allow_tenant_override` 允许租户在 Agent 制品策略中覆盖
    Agent CLI 来源；`start_wait` / `start_wait_seconds` 是节点上还没有缓存时启动等待下载的方式；`compatible_fallback` 在版本
    不兼容时选用通道中兼容的最新版本（租户可以覆盖）；`gc_unreferenced_objects` 由周期任务删除对象存储中不再被任何制品记录引用的
    对象；`fetch_verified_only` 只允许为已验证的版本拉取或上传制品；`fail_on_noncompliant_image` 在镜像结构不合规（SSH 节点上
    制品挂载点越出镜像 rootfs）时让实例启动失败。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentPackageSettings, ErrorBody]]
     """


    kwargs = _get_kwargs(
        
    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[AgentPackageSettings, ErrorBody]]:
    """ Agent 制品设置

     超级管理员（需求文档 §9.7，plan-execution-runtime.md 6.1）。`cli_source`：`image`（默认）沿用 Runtime 镜像预装的 Agent CLI；
    `package` 在实例启动、唤醒、重启时按租户的固定版本或通道解析内置 Agent（Claude Code、Codex）的版本，把就绪的制品只读挂载进
    实例（Docker 与 SSH 机器上，且实例的 Runtime 版本声明了 `agent-packages`；Kubernetes 与沙箱平台总是使用镜像中的 CLI）；任何一步不满足都使用镜像中的
    CLI 并发出
    `instance.warning`（`code=agent_package_unavailable`；这个 Agent 没有任何发布版本且租户没有固定版本时静默使用镜像 CLI，不提示），
    不阻止启动。`auto_fetch_on_publish`：发布版本时还没有就绪制品的平台自动拉取。`effective` 为 false 表示开关为 `package`
    却不起作用，`ineffective_reason` 给出原因（`object_storage_not_configured`：部署没有配置对象存储，所有实例使用镜像中的 CLI）。
    其余开关（待确认第 243、248、250–252、262 项，默认值保持原行为）：`allow_tenant_override` 允许租户在 Agent 制品策略中覆盖
    Agent CLI 来源；`start_wait` / `start_wait_seconds` 是节点上还没有缓存时启动等待下载的方式；`compatible_fallback` 在版本
    不兼容时选用通道中兼容的最新版本（租户可以覆盖）；`gc_unreferenced_objects` 由周期任务删除对象存储中不再被任何制品记录引用的
    对象；`fetch_verified_only` 只允许为已验证的版本拉取或上传制品；`fail_on_noncompliant_image` 在镜像结构不合规（SSH 节点上
    制品挂载点越出镜像 rootfs）时让实例启动失败。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentPackageSettings, ErrorBody]
     """


    return sync_detailed(
        client=client,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[AgentPackageSettings, ErrorBody]]:
    """ Agent 制品设置

     超级管理员（需求文档 §9.7，plan-execution-runtime.md 6.1）。`cli_source`：`image`（默认）沿用 Runtime 镜像预装的 Agent CLI；
    `package` 在实例启动、唤醒、重启时按租户的固定版本或通道解析内置 Agent（Claude Code、Codex）的版本，把就绪的制品只读挂载进
    实例（Docker 与 SSH 机器上，且实例的 Runtime 版本声明了 `agent-packages`；Kubernetes 与沙箱平台总是使用镜像中的 CLI）；任何一步不满足都使用镜像中的
    CLI 并发出
    `instance.warning`（`code=agent_package_unavailable`；这个 Agent 没有任何发布版本且租户没有固定版本时静默使用镜像 CLI，不提示），
    不阻止启动。`auto_fetch_on_publish`：发布版本时还没有就绪制品的平台自动拉取。`effective` 为 false 表示开关为 `package`
    却不起作用，`ineffective_reason` 给出原因（`object_storage_not_configured`：部署没有配置对象存储，所有实例使用镜像中的 CLI）。
    其余开关（待确认第 243、248、250–252、262 项，默认值保持原行为）：`allow_tenant_override` 允许租户在 Agent 制品策略中覆盖
    Agent CLI 来源；`start_wait` / `start_wait_seconds` 是节点上还没有缓存时启动等待下载的方式；`compatible_fallback` 在版本
    不兼容时选用通道中兼容的最新版本（租户可以覆盖）；`gc_unreferenced_objects` 由周期任务删除对象存储中不再被任何制品记录引用的
    对象；`fetch_verified_only` 只允许为已验证的版本拉取或上传制品；`fail_on_noncompliant_image` 在镜像结构不合规（SSH 节点上
    制品挂载点越出镜像 rootfs）时让实例启动失败。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[AgentPackageSettings, ErrorBody]]
     """


    kwargs = _get_kwargs(
        
    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[AgentPackageSettings, ErrorBody]]:
    """ Agent 制品设置

     超级管理员（需求文档 §9.7，plan-execution-runtime.md 6.1）。`cli_source`：`image`（默认）沿用 Runtime 镜像预装的 Agent CLI；
    `package` 在实例启动、唤醒、重启时按租户的固定版本或通道解析内置 Agent（Claude Code、Codex）的版本，把就绪的制品只读挂载进
    实例（Docker 与 SSH 机器上，且实例的 Runtime 版本声明了 `agent-packages`；Kubernetes 与沙箱平台总是使用镜像中的 CLI）；任何一步不满足都使用镜像中的
    CLI 并发出
    `instance.warning`（`code=agent_package_unavailable`；这个 Agent 没有任何发布版本且租户没有固定版本时静默使用镜像 CLI，不提示），
    不阻止启动。`auto_fetch_on_publish`：发布版本时还没有就绪制品的平台自动拉取。`effective` 为 false 表示开关为 `package`
    却不起作用，`ineffective_reason` 给出原因（`object_storage_not_configured`：部署没有配置对象存储，所有实例使用镜像中的 CLI）。
    其余开关（待确认第 243、248、250–252、262 项，默认值保持原行为）：`allow_tenant_override` 允许租户在 Agent 制品策略中覆盖
    Agent CLI 来源；`start_wait` / `start_wait_seconds` 是节点上还没有缓存时启动等待下载的方式；`compatible_fallback` 在版本
    不兼容时选用通道中兼容的最新版本（租户可以覆盖）；`gc_unreferenced_objects` 由周期任务删除对象存储中不再被任何制品记录引用的
    对象；`fetch_verified_only` 只允许为已验证的版本拉取或上传制品；`fail_on_noncompliant_image` 在镜像结构不合规（SSH 节点上
    制品挂载点越出镜像 rootfs）时让实例启动失败。错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentPackageSettings, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
