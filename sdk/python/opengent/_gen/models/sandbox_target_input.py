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

from ..models.sandbox_platform_entry import SandboxPlatformEntry
from ..models.sandbox_platform_entry_migration import SandboxPlatformEntryMigration
from ..models.sandbox_target_input_driver import SandboxTargetInputDriver
from ..models.sandbox_target_input_egress_policy import SandboxTargetInputEgressPolicy
from ..models.sandbox_target_input_hosting import SandboxTargetInputHosting
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_target_options import SandboxTargetOptions
  from ..models.sandbox_target_settings import SandboxTargetSettings





T = TypeVar("T", bound="SandboxTargetInput")



@_attrs_define
class SandboxTargetInput:
    """ `type=sandbox` 时必填（需求文档 §8.8.3）。创建后驱动与托管方式不能修改；API Key 另行填写（`setTargetSandboxCredential`）。

        Attributes:
            driver (SandboxTargetInputDriver): 只接受已通过一致性测试并注册的驱动（`listSandboxDrivers`）；`vercel`、`daytona` 为 M7
                预留（plan-m7-sandbox-drivers.md），注册前创建返回 `INVALID_ARGUMENT`
            hosting (SandboxTargetInputHosting): `opensandbox` 只支持 `self-hosted`；`vercel`、`daytona` 只支持 `saas`；`saas`
                需要套餐开放（`allow_saas_sandbox`）并确认数据处理
            endpoint (str): 平台 API 地址（http(s) URL）
            max_concurrency (int): 平台账号的并发限额（同时占用计算资源的实例数上限，调度按它计算容量）
            region (Union[Unset, str]): 数据驻留地域（`saas` 必填）；超过 100 个字符返回 `INVALID_ARGUMENT`（`details.field=sandbox.region`）
            data_processor (Union[Unset, str]): 数据处理方（`saas` 必填）；超过 200 个字符返回
                `INVALID_ARGUMENT`（`details.field=sandbox.data_processor`）
            acknowledge_data_processing (Union[Unset, bool]): `saas` 必须为 true：租户管理员确认代码与密钥将进入第三方平台（§8.8.4）
            egress_policy (Union[Unset, SandboxTargetInputEgressPolicy]): 省略时为
                `sandbox`。实例出站的网络层限制由谁执行。`sandbox`（默认）：平台在创建沙箱时下发默认拒绝、只放行平台地址的网络策略。`cluster`：只用于自托管的 `opensandbox`，平台不下发网络策略（例如
                OpenSandbox 的 gVisor 运行时不支持网络策略），由管理员在集群中用 NetworkPolicy 把沙箱的出站限制为平台地址（`ops-sandbox-target.md`）。两种方式下实例的出站规则都由
                Gateway 执行
            sandbox_url (Union[Unset, str]): 只用于 `e2b`：沙箱流量入口（自托管平台的 client-proxy，例如 E2B Embed 的
                `http://<主机>:3002`）；为空时按平台约定推导。`e2b` 的 `endpoint` 与 `sandbox_url` 只允许 https，或私有 / 回环 IP 上的 http
            platform_entry (Union[Unset, SandboxPlatformEntry]): 实例访问平台（注册服务、Tunnel Hub、凭据代换端点）的入口（D-
                080）。`direct`（默认）：平台公布的地址（`tunnel.*_public_addr`）。`relay`：部署配置的公网中继地址（`tunnel.relay_entry`），用于平台不能对公网开放、而沙箱平台（例如
                E2B 云）只允许访问公网地址时；部署未配置中继时返回 `INVALID_STATE`（`details.reason=relay_not_configured`）。只影响之后新建的沙箱，已有实例在重建前沿用原入口
            platform_entry_migration (Union[Unset, SandboxPlatformEntryMigration]): 修改平台入口后已有实例的处理（确认事项
                54）。`keep_until_rebuild`（默认）：已有实例在重建前沿用原入口。`rebuild_on_next_wake`：使用另一个入口的实例下一次启动或唤醒时自动改为重建（先做重建前快照，数据从快照恢复，与手动
                `:rebuild` 相同），新沙箱使用目标当前的入口；没有配置快照存储、或实例有未完成的恢复时按原入口启动并记录实例警告 `platform_entry_rebuild_skipped`
            options (Union[Unset, SandboxTargetOptions]): 按驱动校验的非机密选项（M7-1），创建后不能修改；凭据不得放在这里（只经 `setTargetSandboxCredential`
                写入）。值为 1–100 个字母、数字、`_`、`.` 或 `-`。
                - `opensandbox`：没有选项（省略或空对象）。
                - `e2b`：`session_cap` 可选（单次运行上限，见该字段）。
                - `vercel`：`team_id`、`project_id` 必填（Access Token 覆盖整个 team，沙箱按 team + project 寻址）；`region` 可选（Vercel 区域，例如
                `iad1`、`fra1`；为空时使用项目的默认区域，再其次 `iad1`；快照只在所在区域，创建后不能修改）。
                - `daytona`：`region` 可选（为空时使用组织默认区域）。
                其他键返回 `INVALID_ARGUMENT`（`details.field=sandbox.options`）。
                 Example: {'team_id': 'team_abc123', 'project_id': 'prj_def456'}.
            settings (Union[Unset, SandboxTargetSettings]): 沙箱目标创建后可以修改的设置（D-083；用户待确认第 99、121 / 130 / 143、129、140 项）。与
                `options`（沙箱的寻址，创建后不能修改）
                不同，这些设置可以随时经 `updateTarget` 的 `sandbox_settings` 修改，省略的项保持不变（创建时省略的项为默认值，即确认时的行为）。
                所有项在请求中都可以省略（没有 schema
                默认值，便于部分修改）；响应中总是给出全部适用的项：`snapshot_retention`、`snapshot_expiration_days`、`resource_shape` 只用于
                `vercel`，其他驱动设置它们为
                `INVALID_ARGUMENT`。
                 Example: {'strict_account_checks': False, 'custom_images': True, 'snapshot_retention': 1,
                'snapshot_expiration_days': 0, 'resource_shape': 'round_up'}.
     """

    driver: SandboxTargetInputDriver
    hosting: SandboxTargetInputHosting
    endpoint: str
    max_concurrency: int
    region: Union[Unset, str] = UNSET
    data_processor: Union[Unset, str] = UNSET
    acknowledge_data_processing: Union[Unset, bool] = UNSET
    egress_policy: Union[Unset, SandboxTargetInputEgressPolicy] = UNSET
    sandbox_url: Union[Unset, str] = UNSET
    platform_entry: Union[Unset, SandboxPlatformEntry] = UNSET
    platform_entry_migration: Union[Unset, SandboxPlatformEntryMigration] = UNSET
    options: Union[Unset, 'SandboxTargetOptions'] = UNSET
    settings: Union[Unset, 'SandboxTargetSettings'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_target_options import SandboxTargetOptions
        from ..models.sandbox_target_settings import SandboxTargetSettings
        driver = self.driver.value

        hosting = self.hosting.value

        endpoint = self.endpoint

        max_concurrency = self.max_concurrency

        region = self.region

        data_processor = self.data_processor

        acknowledge_data_processing = self.acknowledge_data_processing

        egress_policy: Union[Unset, str] = UNSET
        if not isinstance(self.egress_policy, Unset):
            egress_policy = self.egress_policy.value


        sandbox_url = self.sandbox_url

        platform_entry: Union[Unset, str] = UNSET
        if not isinstance(self.platform_entry, Unset):
            platform_entry = self.platform_entry.value


        platform_entry_migration: Union[Unset, str] = UNSET
        if not isinstance(self.platform_entry_migration, Unset):
            platform_entry_migration = self.platform_entry_migration.value


        options: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.options, Unset):
            options = self.options.to_dict()

        settings: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.settings, Unset):
            settings = self.settings.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "driver": driver,
            "hosting": hosting,
            "endpoint": endpoint,
            "max_concurrency": max_concurrency,
        })
        if region is not UNSET:
            field_dict["region"] = region
        if data_processor is not UNSET:
            field_dict["data_processor"] = data_processor
        if acknowledge_data_processing is not UNSET:
            field_dict["acknowledge_data_processing"] = acknowledge_data_processing
        if egress_policy is not UNSET:
            field_dict["egress_policy"] = egress_policy
        if sandbox_url is not UNSET:
            field_dict["sandbox_url"] = sandbox_url
        if platform_entry is not UNSET:
            field_dict["platform_entry"] = platform_entry
        if platform_entry_migration is not UNSET:
            field_dict["platform_entry_migration"] = platform_entry_migration
        if options is not UNSET:
            field_dict["options"] = options
        if settings is not UNSET:
            field_dict["settings"] = settings

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_target_options import SandboxTargetOptions
        from ..models.sandbox_target_settings import SandboxTargetSettings
        d = dict(src_dict)
        driver = SandboxTargetInputDriver(d.pop("driver"))




        hosting = SandboxTargetInputHosting(d.pop("hosting"))




        endpoint = d.pop("endpoint")

        max_concurrency = d.pop("max_concurrency")

        region = d.pop("region", UNSET)

        data_processor = d.pop("data_processor", UNSET)

        acknowledge_data_processing = d.pop("acknowledge_data_processing", UNSET)

        _egress_policy = d.pop("egress_policy", UNSET)
        egress_policy: Union[Unset, SandboxTargetInputEgressPolicy]
        if isinstance(_egress_policy,  Unset):
            egress_policy = UNSET
        else:
            egress_policy = SandboxTargetInputEgressPolicy(_egress_policy)




        sandbox_url = d.pop("sandbox_url", UNSET)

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




        _options = d.pop("options", UNSET)
        options: Union[Unset, SandboxTargetOptions]
        if isinstance(_options,  Unset):
            options = UNSET
        else:
            options = SandboxTargetOptions.from_dict(_options)




        _settings = d.pop("settings", UNSET)
        settings: Union[Unset, SandboxTargetSettings]
        if isinstance(_settings,  Unset):
            settings = UNSET
        else:
            settings = SandboxTargetSettings.from_dict(_settings)




        sandbox_target_input = cls(
            driver=driver,
            hosting=hosting,
            endpoint=endpoint,
            max_concurrency=max_concurrency,
            region=region,
            data_processor=data_processor,
            acknowledge_data_processing=acknowledge_data_processing,
            egress_policy=egress_policy,
            sandbox_url=sandbox_url,
            platform_entry=platform_entry,
            platform_entry_migration=platform_entry_migration,
            options=options,
            settings=settings,
        )


        sandbox_target_input.additional_properties = d
        return sandbox_target_input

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
