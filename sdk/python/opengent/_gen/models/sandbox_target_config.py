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
from ..models.sandbox_target_config_driver import SandboxTargetConfigDriver
from ..models.sandbox_target_config_egress_policy import SandboxTargetConfigEgressPolicy
from ..models.sandbox_target_config_hosting import SandboxTargetConfigHosting
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_capabilities import SandboxCapabilities
  from ..models.sandbox_check import SandboxCheck
  from ..models.sandbox_resource_limits import SandboxResourceLimits
  from ..models.sandbox_target_options import SandboxTargetOptions
  from ..models.sandbox_target_settings import SandboxTargetSettings
  from ..models.sandbox_template import SandboxTemplate





T = TypeVar("T", bound="SandboxTargetConfig")



@_attrs_define
class SandboxTargetConfig:
    """ 
        Attributes:
            settings (SandboxTargetSettings): 沙箱目标创建后可以修改的设置（D-083；用户待确认第 99、121 / 130 / 143、129、140 项）。与
                `options`（沙箱的寻址，创建后不能修改）
                不同，这些设置可以随时经 `updateTarget` 的 `sandbox_settings` 修改，省略的项保持不变（创建时省略的项为默认值，即确认时的行为）。
                所有项在请求中都可以省略（没有 schema
                默认值，便于部分修改）；响应中总是给出全部适用的项：`snapshot_retention`、`snapshot_expiration_days`、`resource_shape` 只用于
                `vercel`，其他驱动设置它们为
                `INVALID_ARGUMENT`。
                 Example: {'strict_account_checks': False, 'custom_images': True, 'snapshot_retention': 1,
                'snapshot_expiration_days': 0, 'resource_shape': 'round_up'}.
            driver_offered (bool): 平台是否仍提供该驱动（`getSandboxDriverSettings`）；为 false 时不能再用它新建目标，这个目标与其上的实例照常工作
            egress_mode (SandboxEgressMode): 沙箱目标的出站方式（M7-6，plan-m7-sandbox-drivers.md 第五节）。`tunnel`（默认）：出站经实例主动隧道交给 Gateway
                判定，规则、审批与
                拦截记录全部可用。`platform`：出站规则翻译为沙箱平台的原生策略、直连互联网（不占 Gateway 带宽），只对 `egress_modes` 含 `platform`
                的驱动开放；平台不报告被拦截的连接，拦截记录与"从拦截记录申请放行"不可用，不能精确表达的规则按"失败即收紧"丢弃或收窄
                （`getTargetEgressTranslation`）。规则收紧 60 秒内没能下发到平台时实例改为只放行平台地址（实例警告 `egress_policy_fallback`），
                仍失败则停止实例（`egress_policy_unenforced`）。
            egress_modes (list[SandboxEgressMode]): 驱动支持的出站方式（所有驱动支持 `tunnel`）
            egress_pending (int): 原生出站策略最近一次没能下发的运行中实例数（`egress_mode=platform`，或改回 `tunnel` 后尚未收回）
            driver (SandboxTargetConfigDriver):
            options (SandboxTargetOptions): 按驱动校验的非机密选项（M7-1），创建后不能修改；凭据不得放在这里（只经 `setTargetSandboxCredential` 写入）。值为 1–100
                个字母、数字、`_`、`.` 或 `-`。
                - `opensandbox`：没有选项（省略或空对象）。
                - `e2b`：`session_cap` 可选（单次运行上限，见该字段）。
                - `vercel`：`team_id`、`project_id` 必填（Access Token 覆盖整个 team，沙箱按 team + project 寻址）；`region` 可选（Vercel 区域，例如
                `iad1`、`fra1`；为空时使用项目的默认区域，再其次 `iad1`；快照只在所在区域，创建后不能修改）。
                - `daytona`：`region` 可选（为空时使用组织默认区域）。
                其他键返回 `INVALID_ARGUMENT`（`details.field=sandbox.options`）。
                 Example: {'team_id': 'team_abc123', 'project_id': 'prj_def456'}.
            capabilities (SandboxCapabilities): 沙箱目标（或驱动）的能力声明（M7-1，`arch-provider.md`"能力声明"）：驱动默认值按目标配置覆盖托管方式。
                `hibernate=stop` 的目标休眠即停止：唤醒为冷启动，正在运行的进程会重启（界面须标注）。
            limits (SandboxResourceLimits): 单个实例的资源上限（M7-1）：驱动声明与最近一次凭据校验读到的账号上限中逐项较严的一组；0 表示不限。规格超出上限的实例不调度到该目标（失败原因
                `NO_CAPACITY`，消息写明超出的项）
            hosting (SandboxTargetConfigHosting):
            endpoint (str):
            region (str):
            data_processor (str):
            max_concurrency (int):
            running_instances (int): 当前占用计算资源的实例数
            key_last4 (str): API Key 末 4 位；空表示尚未填写
            egress_policy (SandboxTargetConfigEgressPolicy): 实例出站的网络层限制由谁执行（见 `SandboxTargetInput.egress_policy`）
            platform_entry (SandboxPlatformEntry): 实例访问平台（注册服务、Tunnel Hub、凭据代换端点）的入口（D-
                080）。`direct`（默认）：平台公布的地址（`tunnel.*_public_addr`）。`relay`：部署配置的公网中继地址（`tunnel.relay_entry`），用于平台不能对公网开放、而沙箱平台（例如
                E2B 云）只允许访问公网地址时；部署未配置中继时返回 `INVALID_STATE`（`details.reason=relay_not_configured`）。只影响之后新建的沙箱，已有实例在重建前沿用原入口
            relay_available (bool): 部署是否配置了公网中继地址（`tunnel.relay_entry`）；为 false 时不能选择 `relay`
            instances_on_other_entry (int): 仍使用另一个入口创建的沙箱的实例数（修改入口后，重建之前沿用原入口）
            platform_entry_migration (SandboxPlatformEntryMigration): 修改平台入口后已有实例的处理（确认事项
                54）。`keep_until_rebuild`（默认）：已有实例在重建前沿用原入口。`rebuild_on_next_wake`：使用另一个入口的实例下一次启动或唤醒时自动改为重建（先做重建前快照，数据从快照恢复，与手动
                `:rebuild` 相同），新沙箱使用目标当前的入口；没有配置快照存储、或实例有未完成的恢复时按原入口启动并记录实例警告 `platform_entry_rebuild_skipped`
            platform_entry_editable (bool): 当前调用者能否修改 `platform_entry`（中继设置 `platform_entry_chooser=super_admin_only`
                时只有超级管理员可以）
            relay_selectable (bool): 当前调用者能否选择 `relay`：部署配置了中继，且按 `platform_entry_chooser` 有权选择（`by_plan` 时要求套餐
                `allow_relay`）
            check (Union[Unset, SandboxCheck]):
            sandbox_url (Union[Unset, str]): 沙箱流量入口（`e2b`）；空表示按平台约定推导
            templates (Union[Unset, list['SandboxTemplate']]): 目标上由 Runtime 镜像构建的模板（`e2b`；最近更新的在前）。凭据校验通过后预先构建默认 Runtime 版本
                × 默认规格的模板，其余在首次启动时构建
     """

    settings: 'SandboxTargetSettings'
    driver_offered: bool
    egress_mode: SandboxEgressMode
    egress_modes: list[SandboxEgressMode]
    egress_pending: int
    driver: SandboxTargetConfigDriver
    options: 'SandboxTargetOptions'
    capabilities: 'SandboxCapabilities'
    limits: 'SandboxResourceLimits'
    hosting: SandboxTargetConfigHosting
    endpoint: str
    region: str
    data_processor: str
    max_concurrency: int
    running_instances: int
    key_last4: str
    egress_policy: SandboxTargetConfigEgressPolicy
    platform_entry: SandboxPlatformEntry
    relay_available: bool
    instances_on_other_entry: int
    platform_entry_migration: SandboxPlatformEntryMigration
    platform_entry_editable: bool
    relay_selectable: bool
    check: Union[Unset, 'SandboxCheck'] = UNSET
    sandbox_url: Union[Unset, str] = UNSET
    templates: Union[Unset, list['SandboxTemplate']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_capabilities import SandboxCapabilities
        from ..models.sandbox_check import SandboxCheck
        from ..models.sandbox_resource_limits import SandboxResourceLimits
        from ..models.sandbox_target_options import SandboxTargetOptions
        from ..models.sandbox_target_settings import SandboxTargetSettings
        from ..models.sandbox_template import SandboxTemplate
        settings = self.settings.to_dict()

        driver_offered = self.driver_offered

        egress_mode = self.egress_mode.value

        egress_modes = []
        for egress_modes_item_data in self.egress_modes:
            egress_modes_item = egress_modes_item_data.value
            egress_modes.append(egress_modes_item)



        egress_pending = self.egress_pending

        driver = self.driver.value

        options = self.options.to_dict()

        capabilities = self.capabilities.to_dict()

        limits = self.limits.to_dict()

        hosting = self.hosting.value

        endpoint = self.endpoint

        region = self.region

        data_processor = self.data_processor

        max_concurrency = self.max_concurrency

        running_instances = self.running_instances

        key_last4 = self.key_last4

        egress_policy = self.egress_policy.value

        platform_entry = self.platform_entry.value

        relay_available = self.relay_available

        instances_on_other_entry = self.instances_on_other_entry

        platform_entry_migration = self.platform_entry_migration.value

        platform_entry_editable = self.platform_entry_editable

        relay_selectable = self.relay_selectable

        check: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.check, Unset):
            check = self.check.to_dict()

        sandbox_url = self.sandbox_url

        templates: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.templates, Unset):
            templates = []
            for templates_item_data in self.templates:
                templates_item = templates_item_data.to_dict()
                templates.append(templates_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "settings": settings,
            "driver_offered": driver_offered,
            "egress_mode": egress_mode,
            "egress_modes": egress_modes,
            "egress_pending": egress_pending,
            "driver": driver,
            "options": options,
            "capabilities": capabilities,
            "limits": limits,
            "hosting": hosting,
            "endpoint": endpoint,
            "region": region,
            "data_processor": data_processor,
            "max_concurrency": max_concurrency,
            "running_instances": running_instances,
            "key_last4": key_last4,
            "egress_policy": egress_policy,
            "platform_entry": platform_entry,
            "relay_available": relay_available,
            "instances_on_other_entry": instances_on_other_entry,
            "platform_entry_migration": platform_entry_migration,
            "platform_entry_editable": platform_entry_editable,
            "relay_selectable": relay_selectable,
        })
        if check is not UNSET:
            field_dict["check"] = check
        if sandbox_url is not UNSET:
            field_dict["sandbox_url"] = sandbox_url
        if templates is not UNSET:
            field_dict["templates"] = templates

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_capabilities import SandboxCapabilities
        from ..models.sandbox_check import SandboxCheck
        from ..models.sandbox_resource_limits import SandboxResourceLimits
        from ..models.sandbox_target_options import SandboxTargetOptions
        from ..models.sandbox_target_settings import SandboxTargetSettings
        from ..models.sandbox_template import SandboxTemplate
        d = dict(src_dict)
        settings = SandboxTargetSettings.from_dict(d.pop("settings"))




        driver_offered = d.pop("driver_offered")

        egress_mode = SandboxEgressMode(d.pop("egress_mode"))




        egress_modes = []
        _egress_modes = d.pop("egress_modes")
        for egress_modes_item_data in (_egress_modes):
            egress_modes_item = SandboxEgressMode(egress_modes_item_data)



            egress_modes.append(egress_modes_item)


        egress_pending = d.pop("egress_pending")

        driver = SandboxTargetConfigDriver(d.pop("driver"))




        options = SandboxTargetOptions.from_dict(d.pop("options"))




        capabilities = SandboxCapabilities.from_dict(d.pop("capabilities"))




        limits = SandboxResourceLimits.from_dict(d.pop("limits"))




        hosting = SandboxTargetConfigHosting(d.pop("hosting"))




        endpoint = d.pop("endpoint")

        region = d.pop("region")

        data_processor = d.pop("data_processor")

        max_concurrency = d.pop("max_concurrency")

        running_instances = d.pop("running_instances")

        key_last4 = d.pop("key_last4")

        egress_policy = SandboxTargetConfigEgressPolicy(d.pop("egress_policy"))




        platform_entry = SandboxPlatformEntry(d.pop("platform_entry"))




        relay_available = d.pop("relay_available")

        instances_on_other_entry = d.pop("instances_on_other_entry")

        platform_entry_migration = SandboxPlatformEntryMigration(d.pop("platform_entry_migration"))




        platform_entry_editable = d.pop("platform_entry_editable")

        relay_selectable = d.pop("relay_selectable")

        _check = d.pop("check", UNSET)
        check: Union[Unset, SandboxCheck]
        if isinstance(_check,  Unset):
            check = UNSET
        else:
            check = SandboxCheck.from_dict(_check)




        sandbox_url = d.pop("sandbox_url", UNSET)

        templates = []
        _templates = d.pop("templates", UNSET)
        for templates_item_data in (_templates or []):
            templates_item = SandboxTemplate.from_dict(templates_item_data)



            templates.append(templates_item)


        sandbox_target_config = cls(
            settings=settings,
            driver_offered=driver_offered,
            egress_mode=egress_mode,
            egress_modes=egress_modes,
            egress_pending=egress_pending,
            driver=driver,
            options=options,
            capabilities=capabilities,
            limits=limits,
            hosting=hosting,
            endpoint=endpoint,
            region=region,
            data_processor=data_processor,
            max_concurrency=max_concurrency,
            running_instances=running_instances,
            key_last4=key_last4,
            egress_policy=egress_policy,
            platform_entry=platform_entry,
            relay_available=relay_available,
            instances_on_other_entry=instances_on_other_entry,
            platform_entry_migration=platform_entry_migration,
            platform_entry_editable=platform_entry_editable,
            relay_selectable=relay_selectable,
            check=check,
            sandbox_url=sandbox_url,
            templates=templates,
        )


        sandbox_target_config.additional_properties = d
        return sandbox_target_config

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
