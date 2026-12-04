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
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_egress_mode import SandboxEgressMode
from ..models.sandbox_platform_entry import SandboxPlatformEntry
from ..models.sandbox_platform_entry_migration import SandboxPlatformEntryMigration
from ..models.update_target_request_min_sandbox_level import (
  UpdateTargetRequestMinSandboxLevel,
)
from ..models.update_target_request_role import UpdateTargetRequestRole
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_target_settings import SandboxTargetSettings
  from ..models.update_sandbox_target_request import UpdateSandboxTargetRequest
  from ..models.update_target_request_labels import UpdateTargetRequestLabels





T = TypeVar("T", bound="UpdateTargetRequest")



@_attrs_define
class UpdateTargetRequest:
    """ 
        Attributes:
            name (Union[Unset, str]):
            min_sandbox_level (Union[Unset, UpdateTargetRequestMinSandboxLevel]):
            labels (Union[Unset, UpdateTargetRequestLabels]): 键 1–63 个字符且不含空白，值最多 255 个字符
            platform_entry (Union[Unset, SandboxPlatformEntry]): 实例访问平台（注册服务、Tunnel Hub、凭据代换端点）的入口（D-
                080）。`direct`（默认）：平台公布的地址（`tunnel.*_public_addr`）。`relay`：部署配置的公网中继地址（`tunnel.relay_entry`），用于平台不能对公网开放、而沙箱平台（例如
                E2B 云）只允许访问公网地址时；部署未配置中继时返回 `INVALID_STATE`（`details.reason=relay_not_configured`）。只影响之后新建的沙箱，已有实例在重建前沿用原入口
            platform_entry_migration (Union[Unset, SandboxPlatformEntryMigration]): 修改平台入口后已有实例的处理（确认事项
                54）。`keep_until_rebuild`（默认）：已有实例在重建前沿用原入口。`rebuild_on_next_wake`：使用另一个入口的实例下一次启动或唤醒时自动改为重建（先做重建前快照，数据从快照恢复，与手动
                `:rebuild` 相同），新沙箱使用目标当前的入口；没有配置快照存储、或实例有未完成的恢复时按原入口启动并记录实例警告 `platform_entry_rebuild_skipped`
            egress_mode (Union[Unset, SandboxEgressMode]): 沙箱目标的出站方式（M7-6，plan-m7-sandbox-drivers.md
                第五节）。`tunnel`（默认）：出站经实例主动隧道交给 Gateway 判定，规则、审批与
                拦截记录全部可用。`platform`：出站规则翻译为沙箱平台的原生策略、直连互联网（不占 Gateway 带宽），只对 `egress_modes` 含 `platform`
                的驱动开放；平台不报告被拦截的连接，拦截记录与"从拦截记录申请放行"不可用，不能精确表达的规则按"失败即收紧"丢弃或收窄
                （`getTargetEgressTranslation`）。规则收紧 60 秒内没能下发到平台时实例改为只放行平台地址（实例警告 `egress_policy_fallback`），
                仍失败则停止实例（`egress_policy_unenforced`）。
            acknowledge_egress_losses (Union[Unset, bool]): 改为 `egress_mode=platform` 时必须为
                true：租户管理员确认翻译损失（`getTargetEgressTranslation`），以及该目标上不再有拦截记录与
                "从拦截记录申请放行"。只用于沙箱平台目标；驱动不支持原生策略、或租户级规则不能翻译时返回 `INVALID_STATE`（`details.reason` 为
                `egress_platform_unsupported` / `egress_policy_too_large` / `egress_red_line_unenforceable`）。运行中实例的策略在 60
                秒内下发或收回
            role (Union[Unset, UpdateTargetRequestRole]): 只有超级管理员可以设置（自定义镜像构建机，CI3）：`builder` 只用于平台资源池租户中的 Docker
                机器，这台机器之后只执行
                构建、不再运行实例。
            build_enabled (Union[Unset, bool]): 只有超级管理员可以设置：让这台 Docker 租户机器兼作本租户的构建机（只在部署允许
                `image_build.allow_tenant_builders` 时生效）。
            sandbox_settings (Union[Unset, SandboxTargetSettings]): 沙箱目标创建后可以修改的设置（D-083；用户待确认第 99、121 / 130 / 143、129、140
                项）。与 `options`（沙箱的寻址，创建后不能修改）
                不同，这些设置可以随时经 `updateTarget` 的 `sandbox_settings` 修改，省略的项保持不变（创建时省略的项为默认值，即确认时的行为）。
                所有项在请求中都可以省略（没有 schema
                默认值，便于部分修改）；响应中总是给出全部适用的项：`snapshot_retention`、`snapshot_expiration_days`、`resource_shape` 只用于
                `vercel`，其他驱动设置它们为
                `INVALID_ARGUMENT`。
                 Example: {'strict_account_checks': False, 'custom_images': True, 'snapshot_retention': 1,
                'snapshot_expiration_days': 0, 'resource_shape': 'round_up'}.
            sandbox (Union[Unset, UpdateSandboxTargetRequest]): 沙箱目标配置的部分修改（只用于 `type=sandbox` 的目标，省略的项保持不变）。
                修改 `driver`、`hosting` 或寻址选项（`options.team_id`、`options.project_id`、`options.region`）要求目标上没有未清除的实例，
                否则返回 `INVALID_STATE`（`details.reason=target_has_instances`）。切换托管方式为 `saas` 需要套餐开放 `allow_saas_sandbox`
                并设置 `acknowledge_data_processing=true`。修改 `driver`、`hosting`、`endpoint`、`sandbox_url` 或 `options` 且已保存 API Key
                时，
                服务端会用已保存的 Key 重新校验并更新目标健康状态。
     """

    name: Union[Unset, str] = UNSET
    min_sandbox_level: Union[Unset, UpdateTargetRequestMinSandboxLevel] = UNSET
    labels: Union[Unset, 'UpdateTargetRequestLabels'] = UNSET
    platform_entry: Union[Unset, SandboxPlatformEntry] = UNSET
    platform_entry_migration: Union[Unset, SandboxPlatformEntryMigration] = UNSET
    egress_mode: Union[Unset, SandboxEgressMode] = UNSET
    acknowledge_egress_losses: Union[Unset, bool] = UNSET
    role: Union[Unset, UpdateTargetRequestRole] = UNSET
    build_enabled: Union[Unset, bool] = UNSET
    sandbox_settings: Union[Unset, 'SandboxTargetSettings'] = UNSET
    sandbox: Union[Unset, 'UpdateSandboxTargetRequest'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_target_settings import SandboxTargetSettings
        from ..models.update_sandbox_target_request import UpdateSandboxTargetRequest
        from ..models.update_target_request_labels import UpdateTargetRequestLabels
        name = self.name

        min_sandbox_level: Union[Unset, str] = UNSET
        if not isinstance(self.min_sandbox_level, Unset):
            min_sandbox_level = self.min_sandbox_level.value


        labels: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()

        platform_entry: Union[Unset, str] = UNSET
        if not isinstance(self.platform_entry, Unset):
            platform_entry = self.platform_entry.value


        platform_entry_migration: Union[Unset, str] = UNSET
        if not isinstance(self.platform_entry_migration, Unset):
            platform_entry_migration = self.platform_entry_migration.value


        egress_mode: Union[Unset, str] = UNSET
        if not isinstance(self.egress_mode, Unset):
            egress_mode = self.egress_mode.value


        acknowledge_egress_losses = self.acknowledge_egress_losses

        role: Union[Unset, str] = UNSET
        if not isinstance(self.role, Unset):
            role = self.role.value


        build_enabled = self.build_enabled

        sandbox_settings: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.sandbox_settings, Unset):
            sandbox_settings = self.sandbox_settings.to_dict()

        sandbox: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.sandbox, Unset):
            sandbox = self.sandbox.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if min_sandbox_level is not UNSET:
            field_dict["min_sandbox_level"] = min_sandbox_level
        if labels is not UNSET:
            field_dict["labels"] = labels
        if platform_entry is not UNSET:
            field_dict["platform_entry"] = platform_entry
        if platform_entry_migration is not UNSET:
            field_dict["platform_entry_migration"] = platform_entry_migration
        if egress_mode is not UNSET:
            field_dict["egress_mode"] = egress_mode
        if acknowledge_egress_losses is not UNSET:
            field_dict["acknowledge_egress_losses"] = acknowledge_egress_losses
        if role is not UNSET:
            field_dict["role"] = role
        if build_enabled is not UNSET:
            field_dict["build_enabled"] = build_enabled
        if sandbox_settings is not UNSET:
            field_dict["sandbox_settings"] = sandbox_settings
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_target_settings import SandboxTargetSettings
        from ..models.update_sandbox_target_request import UpdateSandboxTargetRequest
        from ..models.update_target_request_labels import UpdateTargetRequestLabels
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        _min_sandbox_level = d.pop("min_sandbox_level", UNSET)
        min_sandbox_level: Union[Unset, UpdateTargetRequestMinSandboxLevel]
        if isinstance(_min_sandbox_level,  Unset):
            min_sandbox_level = UNSET
        else:
            min_sandbox_level = UpdateTargetRequestMinSandboxLevel(_min_sandbox_level)




        _labels = d.pop("labels", UNSET)
        labels: Union[Unset, UpdateTargetRequestLabels]
        if isinstance(_labels,  Unset):
            labels = UNSET
        else:
            labels = UpdateTargetRequestLabels.from_dict(_labels)




        _platform_entry = d.pop("platform_entry", UNSET)
        platform_entry: Union[Unset, SandboxPlatformEntry]
        if isinstance(_platform_entry,  Unset):
            platform_entry = UNSET
        else:
            platform_entry = SandboxPlatformEntry(_platform_entry)




        _platform_entry_migration = d.pop("platform_entry_migration", UNSET)
        platform_entry_migration: Union[Unset, SandboxPlatformEntryMigration]
        if isinstance(_platform_entry_migration,  Unset):
            platform_entry_migration = UNSET
        else:
            platform_entry_migration = SandboxPlatformEntryMigration(_platform_entry_migration)




        _egress_mode = d.pop("egress_mode", UNSET)
        egress_mode: Union[Unset, SandboxEgressMode]
        if isinstance(_egress_mode,  Unset):
            egress_mode = UNSET
        else:
            egress_mode = SandboxEgressMode(_egress_mode)




        acknowledge_egress_losses = d.pop("acknowledge_egress_losses", UNSET)

        _role = d.pop("role", UNSET)
        role: Union[Unset, UpdateTargetRequestRole]
        if isinstance(_role,  Unset):
            role = UNSET
        else:
            role = UpdateTargetRequestRole(_role)




        build_enabled = d.pop("build_enabled", UNSET)

        _sandbox_settings = d.pop("sandbox_settings", UNSET)
        sandbox_settings: Union[Unset, SandboxTargetSettings]
        if isinstance(_sandbox_settings,  Unset):
            sandbox_settings = UNSET
        else:
            sandbox_settings = SandboxTargetSettings.from_dict(_sandbox_settings)




        _sandbox = d.pop("sandbox", UNSET)
        sandbox: Union[Unset, UpdateSandboxTargetRequest]
        if isinstance(_sandbox,  Unset):
            sandbox = UNSET
        else:
            sandbox = UpdateSandboxTargetRequest.from_dict(_sandbox)




        update_target_request = cls(
            name=name,
            min_sandbox_level=min_sandbox_level,
            labels=labels,
            platform_entry=platform_entry,
            platform_entry_migration=platform_entry_migration,
            egress_mode=egress_mode,
            acknowledge_egress_losses=acknowledge_egress_losses,
            role=role,
            build_enabled=build_enabled,
            sandbox_settings=sandbox_settings,
            sandbox=sandbox,
        )


        update_target_request.additional_properties = d
        return update_target_request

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
