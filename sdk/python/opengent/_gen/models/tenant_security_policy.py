from collections.abc import Mapping
from typing import (
    TYPE_CHECKING,
    Any,
    BinaryIO,
    Generator,
    Optional,
    TextIO,
    TypeVar,
    Union,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.tenant_security_policy_break_glass_approval import (
    TenantSecurityPolicyBreakGlassApproval,
)
from ..models.tenant_security_policy_continuation_model_mismatch import (
    TenantSecurityPolicyContinuationModelMismatch,
)
from ..models.tenant_security_policy_ide_extension_marketplace import (
    TenantSecurityPolicyIdeExtensionMarketplace,
)
from ..models.tenant_security_policy_ide_terminal_env import (
    TenantSecurityPolicyIdeTerminalEnv,
)
from ..models.tenant_security_policy_min_sandbox_level import (
    TenantSecurityPolicyMinSandboxLevel,
)
from ..models.tenant_security_policy_model_gateway_restart_changes import (
    TenantSecurityPolicyModelGatewayRestartChanges,
)
from ..models.tenant_security_policy_model_gateway_unrouted_keys import (
    TenantSecurityPolicyModelGatewayUnroutedKeys,
)
from ..models.tenant_security_policy_model_virtual_key_issuers import (
    TenantSecurityPolicyModelVirtualKeyIssuers,
)
from ..models.tenant_security_policy_rebuild_snapshot_fallback import (
    TenantSecurityPolicyRebuildSnapshotFallback,
)
from ..models.tenant_security_policy_sandbox_upgrade_apply import (
    TenantSecurityPolicySandboxUpgradeApply,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantSecurityPolicy")



@_attrs_define
class TenantSecurityPolicy:
    """ 
        Attributes:
            min_sandbox_level (TenantSecurityPolicyMinSandboxLevel):
            allow_member_capabilities (bool): 是否允许成员在实例内自行添加 Skill / MCP（需求文档 §9.8）
            allow_direct_model_keys (Union[Unset, bool]): 是否允许模型供应商以"直接注入"方式使用 Key（需求文档 §6.5，D-057）；省略时为
                true。关闭时本租户不能存在直接注入的
                供应商（否则 `INVALID_STATE`，`details.model_provider_ids` 列出它们），实例只经凭据代换使用模型。
            break_glass_approval (Union[Unset, TenantSecurityPolicyBreakGlassApproval]): 受控访问的审批方式（需求文档
                §7.3）：`notify`（默认）申请后立即生效并通知实例所有者；`owner_approval` 需所有者在
                30 分钟内批准，超时自动拒绝。
            allow_mcp_endpoint (Union[Unset, bool]): 是否允许实例所有者把实例作为 MCP 端点供外部 Agent 使用（M6 M，D-073），默认
                false；省略时保持当前值。变更通知租户全体
                成员。开启后新启动的实例才注册 `/mcp`（运行中的实例重启后生效）。
            instance_model_gateway (Union[Unset, bool]): 是否让实例内的 Agent 经平台内置模型网关（Magpie 内核）使用本租户已发布的路由组（M6 L、D-123），默认
                true；省略时保持当前值。
                部署也要开启模型网关（`model_gateway.enabled`）才生效。开启后实例启动时按 Agent 的协议（Claude Code 为 Anthropic Messages，Codex 为
                OpenAI Responses，Qwen Code 为 OpenAI Chat）判断：实例所在项目有可用的已发布路由组时，该 Agent 改走模型网关（模型
                列表为这些路由组的模型名，实例内只有占位凭据），没有可用路由组时不下发模型并写 `instance.warning`（`code=no_model_route`）。
                部署未开启模型网关或 Runtime 不支持时同样不下发模型；不会回退到单连接模型供应商，也不会解密其 Key。显式设为 false 时退回
                单连接模型供应商（兼容模式）。运行中的实例重启后生效。
            allow_model_virtual_keys (Union[Unset, bool]): 是否允许成员与服务账号签发模型网关虚拟 Key（P1，实例外调用方），默认 false；省略时保持当前值。关闭时不能签发与轮换，
                已签发的 Key 在网关被拒绝（保留，重新开启后恢复，过期与吊销的除外）。
            model_virtual_key_max_ttl_days (Union[Unset, int]): 虚拟 Key 有效期的上限（天），默认 90；省略时保持当前值。只约束之后的签发与轮换。
            ide_terminal_env (Union[Unset, TenantSecurityPolicyIdeTerminalEnv]): 浏览器 IDE（code-server，M6 C17）终端的环境变量（待确认第 29
                项①）：`proxy_only`（默认）只带出站代理变量，终端里的
                `claude` / `codex` 不能使用平台模型；`inherit_t3` 让 IDE 继承 T3 的环境（平台下发的模型配置、绑定的 env 密钥等，
                终端里能直接使用平台模型，但这些变量多一个进程可见）。省略时保持当前值。在下一次打开 IDE 时生效（设置变化时正在运行的
                code-server 会重启）；Runtime 不支持时打开 IDE 返回 `INVALID_STATE`（`details.reason=runtime_upgrade_required`）。
            ide_extension_marketplace (Union[Unset, TenantSecurityPolicyIdeExtensionMarketplace]): code-server 的扩展市场（待确认第 29
                项③）：`default`（默认，Open VSX）、`disabled`（扩展视图中不能搜索与安装市场扩展；
                仍可安装本地 VSIX 文件，不是安全边界）、`custom`（`ide_extension_gallery_url` 指定的 Open VSX 兼容市场）。扩展下载照常
                按实例的出站规则访问，自定义市场的域名需要在出站规则中放行。省略时保持当前值；生效方式与 `ide_terminal_env` 相同。
            ide_extension_gallery_url (Union[Unset, str]): `ide_extension_marketplace=custom` 时必填：Open VSX 兼容市场的根地址（如
                `https://open-vsx.example.com`），必须为
                `https`，不能带用户信息、查询参数或片段；平台据此拼出 `/vscode/gallery`、`/vscode/item` 与 `/vscode/unpkg/…`。
                省略时保持当前值；传空字符串清除。
                 Example: https://open-vsx.example.com.
            rebuild_snapshot_fallback (Union[Unset, TenantSecurityPolicyRebuildSnapshotFallback]): 原为 `failed` 的 OpenSandbox
                沙箱重建、重建前快照做不出来时（待确认第 30 项，D-079）：`auto_restore_latest`（默认）自动
                从 `snapshot_id` 或最近一份可用快照恢复到新的一组卷（`rebuild_from_earlier_snapshot`）；`require_confirmation` 时操作
                以 `SNAPSHOT_FALLBACK_NOT_CONFIRMED` 失败、不删除任何数据（实例警告 `rebuild_data_not_protected`，`reason=confirmation_required`，
                附将要使用的 `snapshot_id`），成员需再次发起 `:rebuild` 并带 `confirm_snapshot_fallback=true` 才从历史快照恢复。
                省略时保持当前值；在之后发起的重建中生效。
            model_gateway_unrouted_keys (Union[Unset, TenantSecurityPolicyModelGatewayUnroutedKeys]):
                `instance_model_gateway` 开启后，没有可用路由组的协议（待确认第 31 项）：`allow_member_keys`（默认）不算平台托管，成员
                仍可绑定该协议的 `OPENAI_API_KEY` / `OPENAI_BASE_URL` 等 env 密钥自行使用；`block_all` 把全部模型变量
                （`ANTHROPIC_*`、`OPENAI_*`）都视为托管：绑定时拒绝（`INVALID_ARGUMENT`，`details.reason=managed_model_env`），已有的
                绑定在实例启动时不注入这些变量（密钥文件照常写入）。成员在实例内仍能自行修改 Agent 的配置文件，要真正限制模型访问还需
                出站规则。省略时保持当前值；实例重启后生效。
            sandbox_upgrade_apply (Union[Unset, TenantSecurityPolicySandboxUpgradeApply]): 沙箱平台目标上 `:upgrade`
                的生效方式（D-084，确认事项 145）。沙箱只在创建时确定镜像，之后的启动只恢复它：
                `on_rebuild`（默认）时换的 Runtime 版本或自定义镜像记在实例上，沙箱继续运行原镜像，直到 `:rebuild`；实例响应的
                `sandbox.upgrade_pending` 提示"待重建后生效"。`auto_rebuild` 时有待生效变更的沙箱实例在下一次启动、唤醒或重启
                （含运行中实例的 `:upgrade`，返回的操作类型为 `rebuild`）时改为受保护的重建：先做重建前快照，再删除沙箱、以新镜像新建并
                从快照恢复（与手动 `:rebuild` 相同，`rebuild_snapshot_fallback` 同样适用），写审计 `rebuildInstance`（`reason=sandbox_image_changed`）；
                不能安全重建（没有快照存储、有未完成的恢复、快照配额已满）时照常启动并发出实例警告 `sandbox_upgrade_rebuild_skipped`。
                节点型目标（Docker / K8s / SSH）不受影响（启动时就换镜像）。省略时保持当前值。
            model_virtual_key_issuers (Union[Unset, TenantSecurityPolicyModelVirtualKeyIssuers]): 谁能签发与轮换模型 API Key（虚拟
                Key）：`all_members`（默认）项目的任何成员都能在该项目中签发；`project_admins` 只有项目管理员
                与租户管理员可以（服务账号不受限制）。项目可以用 `model_key_issuers` 覆盖。已签发的 Key 不受影响；吊销不受限制。省略时保持当前值。
            model_virtual_key_member_limit (Union[Unset, int]): 每个成员（含服务账号）在本租户内同时有效的模型 API Key 数上限，默认
                20；省略时保持当前值。只约束之后的签发，已有的 Key 不吊销。
            model_virtual_key_project_admins_loosen (Union[Unset, bool]): 允许项目管理员放宽本项目的签发人范围（第 157 项），默认 false：租户策略
                `model_virtual_key_issuers` 为 `project_admins` 时，
                项目 `model_key_issuers` 改为 `all_members` 需要租户管理员（`PERMISSION_DENIED`，`details.reason=tenant_admin_required`）；
                开启后该项目的项目管理员也可以。收紧与回到 `inherit` 一直不受限制。修改写在 `updateProject` 的审计参数中。省略时保持当前值。
            continuation_model_mismatch (Union[Unset, TenantSecurityPolicyContinuationModelMismatch]): Responses 的
                continuation（`previous_response_id`）请求的模型名不是绑定的路由组的模型名时（第 191 项）：`reject`（默认）
                `INVALID_ARGUMENT`，不调用上游；`ignore` 忽略请求中的模型名，照常按绑定的连接、账户与发布版本继续（上游模型取绑定成员的
                后端模型，账本的请求模型仍是请求中的名字）。绑定的归属、哈希、有效期与撤销校验不受影响；虚拟 Key 的模型名限制仍按请求中的
                名字判断。省略时保持当前值；下一个请求即生效。
            record_backend_cost (Union[Unset, bool]): 记录外部后端上报的实际费用（第 202 项，默认
                false：后端费用只在外部连接的“额度与用量”“对账”页实时显示，不入账）。开启后租户管理员
                可以对具备 `usage.reconcile` 能力的 New API / Sub2API 外部连接执行 `syncModelGatewayProviderBackendCosts`（部署配置
                `model_gateway.backend_cost_sync_interval` 大于 0 时另有周期同步），按后端请求 ID（`backend_trace_id`）把后端的逐条费用写成单独的费用
                口径（`cost_source = backend`：原始单位与币种，Sub2API 的 `actual_cost` 与标准费用、New API 的额度点数），对应尝试的目录估算在报表中
                标为已冲销（不删除）。只对租户管理员可见（`listLlmUsageBackendCosts`），不分摊到成员，不改变成员与项目管理员看到的用量与费用；只在原始
                记录的 30 天保留期内。关闭后不再同步，已记录的条目保留到 30 天后清理。省略时保持当前值。
            model_gateway_loop_guard (Union[Unset, bool]): 模型网关死循环检测开关（D-122，默认
                false）。开启后，模型网关对流式与翻译路径的回复在内存中做无状态指纹检测：当模型反复输出
                高度重复的文本或推理片段（死循环）时，立即中止上游请求并向客户端返回固定错误事件，同时正常保留截断前已消耗的 Token 计量，
                请求错误分类记为 `loop_detected`。检测只保留滑动窗口内的哈希计数，不保存、不回显、不记录任何回复正文。省略时保持当前值；下一个请求即生效。
            model_gateway_stream_continuation (Union[Unset, bool]): 模型网关受限流中断续写开关（D-122，默认
                false）。仅在跨协议转换的流式路径生效：当上游流在正常输出文本中途断开且未涉及工具调用、
                所用模型支持前缀续写、且输入 Token 未超过预算上限时，网关在同一上游账户内自动以已生成文本作前缀发起至多 2 次续写，
                并把所有轮次的 Token 合并计入账本。省略时保持当前值；下一个请求即生效。
            model_gateway_pii_masking (Union[Unset, bool]): 模型网关纯内存规则 PII 脱敏回填开关（D-122，默认
                false）。开启后，网关仅使用内置确定性规则（不下载模型、不调用外部服务）
                在内存中识别邮箱、中国大陆手机号、18 位身份证号、美国 SSN、信用卡号与常见 API 密钥，使用按租户隔离的纯内存随机密钥 HMAC
                生成稳定占位符（保持缓存前缀、跳过历史 thinking/reasoning 块），并在流式与非流式回复返回客户端时无损回填；
                原文与脱敏计数均不落盘、不进日志与账本。与 D-085 有状态 continuation（`previous_response_id`）互斥。省略时保持当前值；下一个请求即生效。
            model_gateway_content_routing (Union[Unset, bool]): 模型网关内容路由与决策模型开关（D-122，默认
                false）。开启后，已发布路由组中配置的规则意图路由（按工具/图片/消息长度/关键词选择成员与推理强度）
                与可选的自有连接决策模型（仅允许本租户已授权给该项目的原生连接，排除第三方外部服务，决策调用独立记账，不持久化回合判定）生效。
                启用按回合内容路由的路由组与 D-085 有状态 continuation 互斥。省略时保持当前值；下一个请求即生效。
            model_gateway_restart_changes (Union[Unset, TenantSecurityPolicyModelGatewayRestartChanges]):
                网关专用模式下运行中实例的模型变更需要重启才能生效时（第 219、220、239 项：从 `pending` 变为有模型——第一次发布路由组、协议增减，
                Runtime Agent 返回 `restart_required`）怎么处理：`on_next_start`（默认）只记日志，下一次启动 / 唤醒 / 重启时生效，不通知成员；
                `warn` 另给实例所有者发一次实例警告 `model_restart_required`（每个实例在下一次启动类操作之前只发一次）；`idle_restart` 在实例空闲时
                （与 `when_idle` 发布相同的判断：最近 30 分钟没有活动、没有固定、没有进行中的操作）由平台重启实例（操作 `restart`，审计
                `restartInstanceForModelChange`），在周期对账（15 分钟）或下一次模型变更时检查。后两种取值下协议被移除时，运行中实例的模型列表
                也立即去掉这些协议的模型（T3 设置中该 Agent 的模型列表为空），进程环境的变化仍等重启。模型供应商模式不受影响。省略时保持当前值；
                修改后由能力同步任务对运行中的实例重新判断。
            hide_tenant_egress_rules (Union[Unset, bool]): 对不能管理租户级出站规则的调用者隐藏租户级规则（第 197 项），默认 false：成员删除租户级规则时返回
                `PERMISSION_DENIED`，
                按项目列出规则时包含租户级规则。开启后这些调用者（项目管理员、成员）删除租户级规则一律得到 `NOT_FOUND`（与规则不存在
                相同），`listEgressRules?project_id=` 只返回该项目自己的规则；租户管理员不受影响。规则本身照常生效。省略时保持当前值。
            targets_require_project_membership (Union[Unset, bool]): 只对至少属于一个项目的成员显示机器与节点（第 198 项），默认
                false：可见范围为"全租户"的机器对租户内所有成员可见，
                包括还没加入任何项目的成员。开启后不属于任何项目的成员 `listTargets` 返回空列表，`getTarget` 与 `listTargetNodes`
                返回 `NOT_FOUND`；租户管理员与项目成员不受影响（项目成员看到的范围仍按"全租户可见 + 指定给所属项目"计算）。
                省略时保持当前值。
     """

    min_sandbox_level: TenantSecurityPolicyMinSandboxLevel
    allow_member_capabilities: bool
    allow_direct_model_keys: Union[Unset, bool] = UNSET
    break_glass_approval: Union[Unset, TenantSecurityPolicyBreakGlassApproval] = UNSET
    allow_mcp_endpoint: Union[Unset, bool] = UNSET
    instance_model_gateway: Union[Unset, bool] = UNSET
    allow_model_virtual_keys: Union[Unset, bool] = UNSET
    model_virtual_key_max_ttl_days: Union[Unset, int] = UNSET
    ide_terminal_env: Union[Unset, TenantSecurityPolicyIdeTerminalEnv] = UNSET
    ide_extension_marketplace: Union[Unset, TenantSecurityPolicyIdeExtensionMarketplace] = UNSET
    ide_extension_gallery_url: Union[Unset, str] = UNSET
    rebuild_snapshot_fallback: Union[Unset, TenantSecurityPolicyRebuildSnapshotFallback] = UNSET
    model_gateway_unrouted_keys: Union[Unset, TenantSecurityPolicyModelGatewayUnroutedKeys] = UNSET
    sandbox_upgrade_apply: Union[Unset, TenantSecurityPolicySandboxUpgradeApply] = UNSET
    model_virtual_key_issuers: Union[Unset, TenantSecurityPolicyModelVirtualKeyIssuers] = UNSET
    model_virtual_key_member_limit: Union[Unset, int] = UNSET
    model_virtual_key_project_admins_loosen: Union[Unset, bool] = UNSET
    continuation_model_mismatch: Union[Unset, TenantSecurityPolicyContinuationModelMismatch] = UNSET
    record_backend_cost: Union[Unset, bool] = UNSET
    model_gateway_loop_guard: Union[Unset, bool] = UNSET
    model_gateway_stream_continuation: Union[Unset, bool] = UNSET
    model_gateway_pii_masking: Union[Unset, bool] = UNSET
    model_gateway_content_routing: Union[Unset, bool] = UNSET
    model_gateway_restart_changes: Union[Unset, TenantSecurityPolicyModelGatewayRestartChanges] = UNSET
    hide_tenant_egress_rules: Union[Unset, bool] = UNSET
    targets_require_project_membership: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        min_sandbox_level = self.min_sandbox_level.value

        allow_member_capabilities = self.allow_member_capabilities

        allow_direct_model_keys = self.allow_direct_model_keys

        break_glass_approval: Union[Unset, str] = UNSET
        if not isinstance(self.break_glass_approval, Unset):
            break_glass_approval = self.break_glass_approval.value


        allow_mcp_endpoint = self.allow_mcp_endpoint

        instance_model_gateway = self.instance_model_gateway

        allow_model_virtual_keys = self.allow_model_virtual_keys

        model_virtual_key_max_ttl_days = self.model_virtual_key_max_ttl_days

        ide_terminal_env: Union[Unset, str] = UNSET
        if not isinstance(self.ide_terminal_env, Unset):
            ide_terminal_env = self.ide_terminal_env.value


        ide_extension_marketplace: Union[Unset, str] = UNSET
        if not isinstance(self.ide_extension_marketplace, Unset):
            ide_extension_marketplace = self.ide_extension_marketplace.value


        ide_extension_gallery_url = self.ide_extension_gallery_url

        rebuild_snapshot_fallback: Union[Unset, str] = UNSET
        if not isinstance(self.rebuild_snapshot_fallback, Unset):
            rebuild_snapshot_fallback = self.rebuild_snapshot_fallback.value


        model_gateway_unrouted_keys: Union[Unset, str] = UNSET
        if not isinstance(self.model_gateway_unrouted_keys, Unset):
            model_gateway_unrouted_keys = self.model_gateway_unrouted_keys.value


        sandbox_upgrade_apply: Union[Unset, str] = UNSET
        if not isinstance(self.sandbox_upgrade_apply, Unset):
            sandbox_upgrade_apply = self.sandbox_upgrade_apply.value


        model_virtual_key_issuers: Union[Unset, str] = UNSET
        if not isinstance(self.model_virtual_key_issuers, Unset):
            model_virtual_key_issuers = self.model_virtual_key_issuers.value


        model_virtual_key_member_limit = self.model_virtual_key_member_limit

        model_virtual_key_project_admins_loosen = self.model_virtual_key_project_admins_loosen

        continuation_model_mismatch: Union[Unset, str] = UNSET
        if not isinstance(self.continuation_model_mismatch, Unset):
            continuation_model_mismatch = self.continuation_model_mismatch.value


        record_backend_cost = self.record_backend_cost

        model_gateway_loop_guard = self.model_gateway_loop_guard

        model_gateway_stream_continuation = self.model_gateway_stream_continuation

        model_gateway_pii_masking = self.model_gateway_pii_masking

        model_gateway_content_routing = self.model_gateway_content_routing

        model_gateway_restart_changes: Union[Unset, str] = UNSET
        if not isinstance(self.model_gateway_restart_changes, Unset):
            model_gateway_restart_changes = self.model_gateway_restart_changes.value


        hide_tenant_egress_rules = self.hide_tenant_egress_rules

        targets_require_project_membership = self.targets_require_project_membership


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "min_sandbox_level": min_sandbox_level,
            "allow_member_capabilities": allow_member_capabilities,
        })
        if allow_direct_model_keys is not UNSET:
            field_dict["allow_direct_model_keys"] = allow_direct_model_keys
        if break_glass_approval is not UNSET:
            field_dict["break_glass_approval"] = break_glass_approval
        if allow_mcp_endpoint is not UNSET:
            field_dict["allow_mcp_endpoint"] = allow_mcp_endpoint
        if instance_model_gateway is not UNSET:
            field_dict["instance_model_gateway"] = instance_model_gateway
        if allow_model_virtual_keys is not UNSET:
            field_dict["allow_model_virtual_keys"] = allow_model_virtual_keys
        if model_virtual_key_max_ttl_days is not UNSET:
            field_dict["model_virtual_key_max_ttl_days"] = model_virtual_key_max_ttl_days
        if ide_terminal_env is not UNSET:
            field_dict["ide_terminal_env"] = ide_terminal_env
        if ide_extension_marketplace is not UNSET:
            field_dict["ide_extension_marketplace"] = ide_extension_marketplace
        if ide_extension_gallery_url is not UNSET:
            field_dict["ide_extension_gallery_url"] = ide_extension_gallery_url
        if rebuild_snapshot_fallback is not UNSET:
            field_dict["rebuild_snapshot_fallback"] = rebuild_snapshot_fallback
        if model_gateway_unrouted_keys is not UNSET:
            field_dict["model_gateway_unrouted_keys"] = model_gateway_unrouted_keys
        if sandbox_upgrade_apply is not UNSET:
            field_dict["sandbox_upgrade_apply"] = sandbox_upgrade_apply
        if model_virtual_key_issuers is not UNSET:
            field_dict["model_virtual_key_issuers"] = model_virtual_key_issuers
        if model_virtual_key_member_limit is not UNSET:
            field_dict["model_virtual_key_member_limit"] = model_virtual_key_member_limit
        if model_virtual_key_project_admins_loosen is not UNSET:
            field_dict["model_virtual_key_project_admins_loosen"] = model_virtual_key_project_admins_loosen
        if continuation_model_mismatch is not UNSET:
            field_dict["continuation_model_mismatch"] = continuation_model_mismatch
        if record_backend_cost is not UNSET:
            field_dict["record_backend_cost"] = record_backend_cost
        if model_gateway_loop_guard is not UNSET:
            field_dict["model_gateway_loop_guard"] = model_gateway_loop_guard
        if model_gateway_stream_continuation is not UNSET:
            field_dict["model_gateway_stream_continuation"] = model_gateway_stream_continuation
        if model_gateway_pii_masking is not UNSET:
            field_dict["model_gateway_pii_masking"] = model_gateway_pii_masking
        if model_gateway_content_routing is not UNSET:
            field_dict["model_gateway_content_routing"] = model_gateway_content_routing
        if model_gateway_restart_changes is not UNSET:
            field_dict["model_gateway_restart_changes"] = model_gateway_restart_changes
        if hide_tenant_egress_rules is not UNSET:
            field_dict["hide_tenant_egress_rules"] = hide_tenant_egress_rules
        if targets_require_project_membership is not UNSET:
            field_dict["targets_require_project_membership"] = targets_require_project_membership

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        min_sandbox_level = TenantSecurityPolicyMinSandboxLevel(d.pop("min_sandbox_level"))




        allow_member_capabilities = d.pop("allow_member_capabilities")

        allow_direct_model_keys = d.pop("allow_direct_model_keys", UNSET)

        _break_glass_approval = d.pop("break_glass_approval", UNSET)
        break_glass_approval: Union[Unset, TenantSecurityPolicyBreakGlassApproval]
        if isinstance(_break_glass_approval,  Unset):
            break_glass_approval = UNSET
        else:
            break_glass_approval = TenantSecurityPolicyBreakGlassApproval(_break_glass_approval)




        allow_mcp_endpoint = d.pop("allow_mcp_endpoint", UNSET)

        instance_model_gateway = d.pop("instance_model_gateway", UNSET)

        allow_model_virtual_keys = d.pop("allow_model_virtual_keys", UNSET)

        model_virtual_key_max_ttl_days = d.pop("model_virtual_key_max_ttl_days", UNSET)

        _ide_terminal_env = d.pop("ide_terminal_env", UNSET)
        ide_terminal_env: Union[Unset, TenantSecurityPolicyIdeTerminalEnv]
        if isinstance(_ide_terminal_env,  Unset):
            ide_terminal_env = UNSET
        else:
            ide_terminal_env = TenantSecurityPolicyIdeTerminalEnv(_ide_terminal_env)




        _ide_extension_marketplace = d.pop("ide_extension_marketplace", UNSET)
        ide_extension_marketplace: Union[Unset, TenantSecurityPolicyIdeExtensionMarketplace]
        if isinstance(_ide_extension_marketplace,  Unset):
            ide_extension_marketplace = UNSET
        else:
            ide_extension_marketplace = TenantSecurityPolicyIdeExtensionMarketplace(_ide_extension_marketplace)




        ide_extension_gallery_url = d.pop("ide_extension_gallery_url", UNSET)

        _rebuild_snapshot_fallback = d.pop("rebuild_snapshot_fallback", UNSET)
        rebuild_snapshot_fallback: Union[Unset, TenantSecurityPolicyRebuildSnapshotFallback]
        if isinstance(_rebuild_snapshot_fallback,  Unset):
            rebuild_snapshot_fallback = UNSET
        else:
            rebuild_snapshot_fallback = TenantSecurityPolicyRebuildSnapshotFallback(_rebuild_snapshot_fallback)




        _model_gateway_unrouted_keys = d.pop("model_gateway_unrouted_keys", UNSET)
        model_gateway_unrouted_keys: Union[Unset, TenantSecurityPolicyModelGatewayUnroutedKeys]
        if isinstance(_model_gateway_unrouted_keys,  Unset):
            model_gateway_unrouted_keys = UNSET
        else:
            model_gateway_unrouted_keys = TenantSecurityPolicyModelGatewayUnroutedKeys(_model_gateway_unrouted_keys)




        _sandbox_upgrade_apply = d.pop("sandbox_upgrade_apply", UNSET)
        sandbox_upgrade_apply: Union[Unset, TenantSecurityPolicySandboxUpgradeApply]
        if isinstance(_sandbox_upgrade_apply,  Unset):
            sandbox_upgrade_apply = UNSET
        else:
            sandbox_upgrade_apply = TenantSecurityPolicySandboxUpgradeApply(_sandbox_upgrade_apply)




        _model_virtual_key_issuers = d.pop("model_virtual_key_issuers", UNSET)
        model_virtual_key_issuers: Union[Unset, TenantSecurityPolicyModelVirtualKeyIssuers]
        if isinstance(_model_virtual_key_issuers,  Unset):
            model_virtual_key_issuers = UNSET
        else:
            model_virtual_key_issuers = TenantSecurityPolicyModelVirtualKeyIssuers(_model_virtual_key_issuers)




        model_virtual_key_member_limit = d.pop("model_virtual_key_member_limit", UNSET)

        model_virtual_key_project_admins_loosen = d.pop("model_virtual_key_project_admins_loosen", UNSET)

        _continuation_model_mismatch = d.pop("continuation_model_mismatch", UNSET)
        continuation_model_mismatch: Union[Unset, TenantSecurityPolicyContinuationModelMismatch]
        if isinstance(_continuation_model_mismatch,  Unset):
            continuation_model_mismatch = UNSET
        else:
            continuation_model_mismatch = TenantSecurityPolicyContinuationModelMismatch(_continuation_model_mismatch)




        record_backend_cost = d.pop("record_backend_cost", UNSET)

        model_gateway_loop_guard = d.pop("model_gateway_loop_guard", UNSET)

        model_gateway_stream_continuation = d.pop("model_gateway_stream_continuation", UNSET)

        model_gateway_pii_masking = d.pop("model_gateway_pii_masking", UNSET)

        model_gateway_content_routing = d.pop("model_gateway_content_routing", UNSET)

        _model_gateway_restart_changes = d.pop("model_gateway_restart_changes", UNSET)
        model_gateway_restart_changes: Union[Unset, TenantSecurityPolicyModelGatewayRestartChanges]
        if isinstance(_model_gateway_restart_changes,  Unset):
            model_gateway_restart_changes = UNSET
        else:
            model_gateway_restart_changes = TenantSecurityPolicyModelGatewayRestartChanges(_model_gateway_restart_changes)




        hide_tenant_egress_rules = d.pop("hide_tenant_egress_rules", UNSET)

        targets_require_project_membership = d.pop("targets_require_project_membership", UNSET)

        tenant_security_policy = cls(
            min_sandbox_level=min_sandbox_level,
            allow_member_capabilities=allow_member_capabilities,
            allow_direct_model_keys=allow_direct_model_keys,
            break_glass_approval=break_glass_approval,
            allow_mcp_endpoint=allow_mcp_endpoint,
            instance_model_gateway=instance_model_gateway,
            allow_model_virtual_keys=allow_model_virtual_keys,
            model_virtual_key_max_ttl_days=model_virtual_key_max_ttl_days,
            ide_terminal_env=ide_terminal_env,
            ide_extension_marketplace=ide_extension_marketplace,
            ide_extension_gallery_url=ide_extension_gallery_url,
            rebuild_snapshot_fallback=rebuild_snapshot_fallback,
            model_gateway_unrouted_keys=model_gateway_unrouted_keys,
            sandbox_upgrade_apply=sandbox_upgrade_apply,
            model_virtual_key_issuers=model_virtual_key_issuers,
            model_virtual_key_member_limit=model_virtual_key_member_limit,
            model_virtual_key_project_admins_loosen=model_virtual_key_project_admins_loosen,
            continuation_model_mismatch=continuation_model_mismatch,
            record_backend_cost=record_backend_cost,
            model_gateway_loop_guard=model_gateway_loop_guard,
            model_gateway_stream_continuation=model_gateway_stream_continuation,
            model_gateway_pii_masking=model_gateway_pii_masking,
            model_gateway_content_routing=model_gateway_content_routing,
            model_gateway_restart_changes=model_gateway_restart_changes,
            hide_tenant_egress_rules=hide_tenant_egress_rules,
            targets_require_project_membership=targets_require_project_membership,
        )


        tenant_security_policy.additional_properties = d
        return tenant_security_policy

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> Any:
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: Any) -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
