from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.stream_events_scope import StreamEventsScope
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    scope: Union[Unset, StreamEventsScope] = StreamEventsScope.MINE,
    last_event_id_query: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,
    last_event_id_header: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(last_event_id_header, Unset):
        headers["Last-Event-ID"] = last_event_id_header



    

    params: dict[str, Any] = {}

    json_scope: Union[Unset, str] = UNSET
    if not isinstance(scope, Unset):
        json_scope = scope.value

    params["scope"] = json_scope

    params["last_event_id"] = last_event_id_query


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/events/stream",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, str]]:
    if response.status_code == 200:
        response_200 = response.text
        return response_200

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, str]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    scope: Union[Unset, StreamEventsScope] = StreamEventsScope.MINE,
    last_event_id_query: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,
    last_event_id_header: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, str]]:
    r""" 实例事件流（SSE）

     Server-Sent Events：当前租户中调用者可见实例的变化（需求文档 §6.4、§7.4）。`scope=mine`（默认）只推送自己的实例；
    `scope=tenant` 与 `GET /instances?scope=tenant` 的可见范围一致（租户管理员为全部，项目管理员为所管理项目与自己的实例）。

    事件类型：`instance.updated`（`data` 为实例的状态摘要）、`operation.updated`（`data` 为操作的状态与阶段）、
    `instance.warning`（实例照常启动但有需要注意的情况，`data` 为 `{code, instance_id, agent?, reason?, version?,
    message?}`，
    `instance_id` 是警告所属的实例；`code` 取
    `acp_agent_unavailable`（已启用的 ACP Agent 没有下发，`reason` 为 `no_version` / `model_provider_missing`）或
    `acp_install_failed`（实例内安装失败，`message` 为简短原因）、`rebuild_from_earlier_snapshot`（重建无法读取当前数据，从
    `snapshot_id` 恢复到新的一组卷 `data_generation`，之后的写入保留在原卷 `previous_data_generation` 中，可由管理员人工找回）、
    `rebuild_data_not_protected`（重建被拒绝，原沙箱与卷保持不动，`reason` 为 `no_snapshot` / `volumes_not_retained` /
    `confirmation_required`（租户要求确认后才从历史快照恢复，附 `snapshot_id`、`snapshot_completed_at`）；同时保存在实例的
    `rebuild_warning` 上）、
    `no_model_route`、`agent_package_unavailable`（平台开关\"Agent CLI 来源\"为 `package` 时这个内置 Agent 仍使用镜像中的
    CLI，
    `agent`、`version`，`reason` 为 `no_version` / `incompatible` / `not_fetched` /
    `not_installed`）、`custom_image_unavailable`（自定义镜像无法在推荐的 Runtime 上就绪，下次启动换回标准镜像；
    `custom_image_id`、`runtime_version_id`、`reason` 与实例的 `image_warning` 相同，后者保存在实例上）、
    `egress_policy_fallback`（`egress=platform` 的沙箱目标上收紧后的出站策略 60 秒内没能下发，实例暂时只能访问平台地址，`target_id`）、
    `egress_policy_unenforced`（只放行平台地址的策略也没能下发，实例已被停止，`target_id`；两者另带 `reason`，并保存在实例的
    `egress_warning` 上）、`platform_session_restart_soon`（平台设置 `session_restart_warning_minutes` 大于 0
    时，实例一直不空闲、
    将在 `forced_restart_at`
    被强制重启的提前提醒，`session_deadline`、`target_id`）、`sandbox_upgrade_rebuild_skipped`（租户策略
    `sandbox_upgrade_apply=auto_rebuild` 而本次不能安全重建，照常启动，`reason` 同 `platform_entry_rebuild_skipped`）
    或 `platform_session_limit`（沙箱平台的单次运行上限前实例一直不空闲，已被强制重启，`session_deadline`、`operation_id`、
    `target_id`，M7-5）、`model_restart_required`（租户策略 `model_gateway_restart_changes=warn`
    时，组织的模型变更需要重启实例才能
    生效，`message` 为固定文案；在下一次启动类操作之前只发一次）、`capability_restart_required`（组织的 MCP / Skill / 插件凭据或
    远程 MCP 代理模式变更需要重启实例才能生效并清理旧进程环境中的明文凭据，`message` 为固定文案；空闲时平台自动重启，忙碌时发一次警告与站内通知，D-126）或
    `mcp_gateway_unsupported`（实例运行在不支持 `mcp_gateway` 的旧版 Runtime 上，Gateway 代理型远程 MCP 已跳过并需升级
    Runtime，`mcp_servers`、`message`，D-126））、
    `resync`（续传位置已超出保留期、单连接待发积压超过上限、可见范围或访问权限变化、实例所有权转移，或平台环境 ID
    发布闸门切换，客户端应重新拉取实例列表，并对当前展示告警的实例按游标重载事件历史 `GET /instances/{instance}/events` 以恢复当前运行边界、遇到 `404`/`403`
    时清除已缓存告警）。每个事件的 `id` 单调递增；断线后用 `Last-Event-ID` 请求头
    （或 `last_event_id` 查询参数）续传，保留期为 24 小时。连接空闲时每 15 秒发送一行注释作为心跳。
    错误码：`NOT_FOUND`（租户）、`INVALID_ARGUMENT`。

    Args:
        scope (Union[Unset, StreamEventsScope]):  Default: StreamEventsScope.MINE.
        last_event_id_query (Union[Unset, str]):  Example: 1024.
        x_open_gent_tenant (str):  Example: acme.
        last_event_id_header (Union[Unset, str]):  Example: 1024.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, str]]
     """


    kwargs = _get_kwargs(
        scope=scope,
last_event_id_query=last_event_id_query,
x_open_gent_tenant=x_open_gent_tenant,
last_event_id_header=last_event_id_header,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    scope: Union[Unset, StreamEventsScope] = StreamEventsScope.MINE,
    last_event_id_query: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,
    last_event_id_header: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, str]]:
    r""" 实例事件流（SSE）

     Server-Sent Events：当前租户中调用者可见实例的变化（需求文档 §6.4、§7.4）。`scope=mine`（默认）只推送自己的实例；
    `scope=tenant` 与 `GET /instances?scope=tenant` 的可见范围一致（租户管理员为全部，项目管理员为所管理项目与自己的实例）。

    事件类型：`instance.updated`（`data` 为实例的状态摘要）、`operation.updated`（`data` 为操作的状态与阶段）、
    `instance.warning`（实例照常启动但有需要注意的情况，`data` 为 `{code, instance_id, agent?, reason?, version?,
    message?}`，
    `instance_id` 是警告所属的实例；`code` 取
    `acp_agent_unavailable`（已启用的 ACP Agent 没有下发，`reason` 为 `no_version` / `model_provider_missing`）或
    `acp_install_failed`（实例内安装失败，`message` 为简短原因）、`rebuild_from_earlier_snapshot`（重建无法读取当前数据，从
    `snapshot_id` 恢复到新的一组卷 `data_generation`，之后的写入保留在原卷 `previous_data_generation` 中，可由管理员人工找回）、
    `rebuild_data_not_protected`（重建被拒绝，原沙箱与卷保持不动，`reason` 为 `no_snapshot` / `volumes_not_retained` /
    `confirmation_required`（租户要求确认后才从历史快照恢复，附 `snapshot_id`、`snapshot_completed_at`）；同时保存在实例的
    `rebuild_warning` 上）、
    `no_model_route`、`agent_package_unavailable`（平台开关\"Agent CLI 来源\"为 `package` 时这个内置 Agent 仍使用镜像中的
    CLI，
    `agent`、`version`，`reason` 为 `no_version` / `incompatible` / `not_fetched` /
    `not_installed`）、`custom_image_unavailable`（自定义镜像无法在推荐的 Runtime 上就绪，下次启动换回标准镜像；
    `custom_image_id`、`runtime_version_id`、`reason` 与实例的 `image_warning` 相同，后者保存在实例上）、
    `egress_policy_fallback`（`egress=platform` 的沙箱目标上收紧后的出站策略 60 秒内没能下发，实例暂时只能访问平台地址，`target_id`）、
    `egress_policy_unenforced`（只放行平台地址的策略也没能下发，实例已被停止，`target_id`；两者另带 `reason`，并保存在实例的
    `egress_warning` 上）、`platform_session_restart_soon`（平台设置 `session_restart_warning_minutes` 大于 0
    时，实例一直不空闲、
    将在 `forced_restart_at`
    被强制重启的提前提醒，`session_deadline`、`target_id`）、`sandbox_upgrade_rebuild_skipped`（租户策略
    `sandbox_upgrade_apply=auto_rebuild` 而本次不能安全重建，照常启动，`reason` 同 `platform_entry_rebuild_skipped`）
    或 `platform_session_limit`（沙箱平台的单次运行上限前实例一直不空闲，已被强制重启，`session_deadline`、`operation_id`、
    `target_id`，M7-5）、`model_restart_required`（租户策略 `model_gateway_restart_changes=warn`
    时，组织的模型变更需要重启实例才能
    生效，`message` 为固定文案；在下一次启动类操作之前只发一次）、`capability_restart_required`（组织的 MCP / Skill / 插件凭据或
    远程 MCP 代理模式变更需要重启实例才能生效并清理旧进程环境中的明文凭据，`message` 为固定文案；空闲时平台自动重启，忙碌时发一次警告与站内通知，D-126）或
    `mcp_gateway_unsupported`（实例运行在不支持 `mcp_gateway` 的旧版 Runtime 上，Gateway 代理型远程 MCP 已跳过并需升级
    Runtime，`mcp_servers`、`message`，D-126））、
    `resync`（续传位置已超出保留期、单连接待发积压超过上限、可见范围或访问权限变化、实例所有权转移，或平台环境 ID
    发布闸门切换，客户端应重新拉取实例列表，并对当前展示告警的实例按游标重载事件历史 `GET /instances/{instance}/events` 以恢复当前运行边界、遇到 `404`/`403`
    时清除已缓存告警）。每个事件的 `id` 单调递增；断线后用 `Last-Event-ID` 请求头
    （或 `last_event_id` 查询参数）续传，保留期为 24 小时。连接空闲时每 15 秒发送一行注释作为心跳。
    错误码：`NOT_FOUND`（租户）、`INVALID_ARGUMENT`。

    Args:
        scope (Union[Unset, StreamEventsScope]):  Default: StreamEventsScope.MINE.
        last_event_id_query (Union[Unset, str]):  Example: 1024.
        x_open_gent_tenant (str):  Example: acme.
        last_event_id_header (Union[Unset, str]):  Example: 1024.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, str]
     """


    return sync_detailed(
        client=client,
scope=scope,
last_event_id_query=last_event_id_query,
x_open_gent_tenant=x_open_gent_tenant,
last_event_id_header=last_event_id_header,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    scope: Union[Unset, StreamEventsScope] = StreamEventsScope.MINE,
    last_event_id_query: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,
    last_event_id_header: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, str]]:
    r""" 实例事件流（SSE）

     Server-Sent Events：当前租户中调用者可见实例的变化（需求文档 §6.4、§7.4）。`scope=mine`（默认）只推送自己的实例；
    `scope=tenant` 与 `GET /instances?scope=tenant` 的可见范围一致（租户管理员为全部，项目管理员为所管理项目与自己的实例）。

    事件类型：`instance.updated`（`data` 为实例的状态摘要）、`operation.updated`（`data` 为操作的状态与阶段）、
    `instance.warning`（实例照常启动但有需要注意的情况，`data` 为 `{code, instance_id, agent?, reason?, version?,
    message?}`，
    `instance_id` 是警告所属的实例；`code` 取
    `acp_agent_unavailable`（已启用的 ACP Agent 没有下发，`reason` 为 `no_version` / `model_provider_missing`）或
    `acp_install_failed`（实例内安装失败，`message` 为简短原因）、`rebuild_from_earlier_snapshot`（重建无法读取当前数据，从
    `snapshot_id` 恢复到新的一组卷 `data_generation`，之后的写入保留在原卷 `previous_data_generation` 中，可由管理员人工找回）、
    `rebuild_data_not_protected`（重建被拒绝，原沙箱与卷保持不动，`reason` 为 `no_snapshot` / `volumes_not_retained` /
    `confirmation_required`（租户要求确认后才从历史快照恢复，附 `snapshot_id`、`snapshot_completed_at`）；同时保存在实例的
    `rebuild_warning` 上）、
    `no_model_route`、`agent_package_unavailable`（平台开关\"Agent CLI 来源\"为 `package` 时这个内置 Agent 仍使用镜像中的
    CLI，
    `agent`、`version`，`reason` 为 `no_version` / `incompatible` / `not_fetched` /
    `not_installed`）、`custom_image_unavailable`（自定义镜像无法在推荐的 Runtime 上就绪，下次启动换回标准镜像；
    `custom_image_id`、`runtime_version_id`、`reason` 与实例的 `image_warning` 相同，后者保存在实例上）、
    `egress_policy_fallback`（`egress=platform` 的沙箱目标上收紧后的出站策略 60 秒内没能下发，实例暂时只能访问平台地址，`target_id`）、
    `egress_policy_unenforced`（只放行平台地址的策略也没能下发，实例已被停止，`target_id`；两者另带 `reason`，并保存在实例的
    `egress_warning` 上）、`platform_session_restart_soon`（平台设置 `session_restart_warning_minutes` 大于 0
    时，实例一直不空闲、
    将在 `forced_restart_at`
    被强制重启的提前提醒，`session_deadline`、`target_id`）、`sandbox_upgrade_rebuild_skipped`（租户策略
    `sandbox_upgrade_apply=auto_rebuild` 而本次不能安全重建，照常启动，`reason` 同 `platform_entry_rebuild_skipped`）
    或 `platform_session_limit`（沙箱平台的单次运行上限前实例一直不空闲，已被强制重启，`session_deadline`、`operation_id`、
    `target_id`，M7-5）、`model_restart_required`（租户策略 `model_gateway_restart_changes=warn`
    时，组织的模型变更需要重启实例才能
    生效，`message` 为固定文案；在下一次启动类操作之前只发一次）、`capability_restart_required`（组织的 MCP / Skill / 插件凭据或
    远程 MCP 代理模式变更需要重启实例才能生效并清理旧进程环境中的明文凭据，`message` 为固定文案；空闲时平台自动重启，忙碌时发一次警告与站内通知，D-126）或
    `mcp_gateway_unsupported`（实例运行在不支持 `mcp_gateway` 的旧版 Runtime 上，Gateway 代理型远程 MCP 已跳过并需升级
    Runtime，`mcp_servers`、`message`，D-126））、
    `resync`（续传位置已超出保留期、单连接待发积压超过上限、可见范围或访问权限变化、实例所有权转移，或平台环境 ID
    发布闸门切换，客户端应重新拉取实例列表，并对当前展示告警的实例按游标重载事件历史 `GET /instances/{instance}/events` 以恢复当前运行边界、遇到 `404`/`403`
    时清除已缓存告警）。每个事件的 `id` 单调递增；断线后用 `Last-Event-ID` 请求头
    （或 `last_event_id` 查询参数）续传，保留期为 24 小时。连接空闲时每 15 秒发送一行注释作为心跳。
    错误码：`NOT_FOUND`（租户）、`INVALID_ARGUMENT`。

    Args:
        scope (Union[Unset, StreamEventsScope]):  Default: StreamEventsScope.MINE.
        last_event_id_query (Union[Unset, str]):  Example: 1024.
        x_open_gent_tenant (str):  Example: acme.
        last_event_id_header (Union[Unset, str]):  Example: 1024.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, str]]
     """


    kwargs = _get_kwargs(
        scope=scope,
last_event_id_query=last_event_id_query,
x_open_gent_tenant=x_open_gent_tenant,
last_event_id_header=last_event_id_header,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    scope: Union[Unset, StreamEventsScope] = StreamEventsScope.MINE,
    last_event_id_query: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,
    last_event_id_header: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, str]]:
    r""" 实例事件流（SSE）

     Server-Sent Events：当前租户中调用者可见实例的变化（需求文档 §6.4、§7.4）。`scope=mine`（默认）只推送自己的实例；
    `scope=tenant` 与 `GET /instances?scope=tenant` 的可见范围一致（租户管理员为全部，项目管理员为所管理项目与自己的实例）。

    事件类型：`instance.updated`（`data` 为实例的状态摘要）、`operation.updated`（`data` 为操作的状态与阶段）、
    `instance.warning`（实例照常启动但有需要注意的情况，`data` 为 `{code, instance_id, agent?, reason?, version?,
    message?}`，
    `instance_id` 是警告所属的实例；`code` 取
    `acp_agent_unavailable`（已启用的 ACP Agent 没有下发，`reason` 为 `no_version` / `model_provider_missing`）或
    `acp_install_failed`（实例内安装失败，`message` 为简短原因）、`rebuild_from_earlier_snapshot`（重建无法读取当前数据，从
    `snapshot_id` 恢复到新的一组卷 `data_generation`，之后的写入保留在原卷 `previous_data_generation` 中，可由管理员人工找回）、
    `rebuild_data_not_protected`（重建被拒绝，原沙箱与卷保持不动，`reason` 为 `no_snapshot` / `volumes_not_retained` /
    `confirmation_required`（租户要求确认后才从历史快照恢复，附 `snapshot_id`、`snapshot_completed_at`）；同时保存在实例的
    `rebuild_warning` 上）、
    `no_model_route`、`agent_package_unavailable`（平台开关\"Agent CLI 来源\"为 `package` 时这个内置 Agent 仍使用镜像中的
    CLI，
    `agent`、`version`，`reason` 为 `no_version` / `incompatible` / `not_fetched` /
    `not_installed`）、`custom_image_unavailable`（自定义镜像无法在推荐的 Runtime 上就绪，下次启动换回标准镜像；
    `custom_image_id`、`runtime_version_id`、`reason` 与实例的 `image_warning` 相同，后者保存在实例上）、
    `egress_policy_fallback`（`egress=platform` 的沙箱目标上收紧后的出站策略 60 秒内没能下发，实例暂时只能访问平台地址，`target_id`）、
    `egress_policy_unenforced`（只放行平台地址的策略也没能下发，实例已被停止，`target_id`；两者另带 `reason`，并保存在实例的
    `egress_warning` 上）、`platform_session_restart_soon`（平台设置 `session_restart_warning_minutes` 大于 0
    时，实例一直不空闲、
    将在 `forced_restart_at`
    被强制重启的提前提醒，`session_deadline`、`target_id`）、`sandbox_upgrade_rebuild_skipped`（租户策略
    `sandbox_upgrade_apply=auto_rebuild` 而本次不能安全重建，照常启动，`reason` 同 `platform_entry_rebuild_skipped`）
    或 `platform_session_limit`（沙箱平台的单次运行上限前实例一直不空闲，已被强制重启，`session_deadline`、`operation_id`、
    `target_id`，M7-5）、`model_restart_required`（租户策略 `model_gateway_restart_changes=warn`
    时，组织的模型变更需要重启实例才能
    生效，`message` 为固定文案；在下一次启动类操作之前只发一次）、`capability_restart_required`（组织的 MCP / Skill / 插件凭据或
    远程 MCP 代理模式变更需要重启实例才能生效并清理旧进程环境中的明文凭据，`message` 为固定文案；空闲时平台自动重启，忙碌时发一次警告与站内通知，D-126）或
    `mcp_gateway_unsupported`（实例运行在不支持 `mcp_gateway` 的旧版 Runtime 上，Gateway 代理型远程 MCP 已跳过并需升级
    Runtime，`mcp_servers`、`message`，D-126））、
    `resync`（续传位置已超出保留期、单连接待发积压超过上限、可见范围或访问权限变化、实例所有权转移，或平台环境 ID
    发布闸门切换，客户端应重新拉取实例列表，并对当前展示告警的实例按游标重载事件历史 `GET /instances/{instance}/events` 以恢复当前运行边界、遇到 `404`/`403`
    时清除已缓存告警）。每个事件的 `id` 单调递增；断线后用 `Last-Event-ID` 请求头
    （或 `last_event_id` 查询参数）续传，保留期为 24 小时。连接空闲时每 15 秒发送一行注释作为心跳。
    错误码：`NOT_FOUND`（租户）、`INVALID_ARGUMENT`。

    Args:
        scope (Union[Unset, StreamEventsScope]):  Default: StreamEventsScope.MINE.
        last_event_id_query (Union[Unset, str]):  Example: 1024.
        x_open_gent_tenant (str):  Example: acme.
        last_event_id_header (Union[Unset, str]):  Example: 1024.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, str]
     """


    return (await asyncio_detailed(
        client=client,
scope=scope,
last_event_id_query=last_event_id_query,
x_open_gent_tenant=x_open_gent_tenant,
last_event_id_header=last_event_id_header,

    )).parsed
