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
    错误码：`PERMISSION_DENIED`。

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
    错误码：`PERMISSION_DENIED`。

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
    错误码：`PERMISSION_DENIED`。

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
    错误码：`PERMISSION_DENIED`。

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[AgentPackageSettings, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,

    )).parsed
