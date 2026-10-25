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

from ..models.agent_package_settings_cli_source import AgentPackageSettingsCliSource
from ..models.agent_package_settings_ineffective_reason import (
    AgentPackageSettingsIneffectiveReason,
)
from ..models.agent_package_settings_start_wait import AgentPackageSettingsStartWait
from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentPackageSettings")



@_attrs_define
class AgentPackageSettings:
    """ 
        Attributes:
            cli_source (AgentPackageSettingsCliSource): Agent CLI 来源：image 使用 Runtime 镜像预装的 CLI（默认）；package 按版本挂载制品，失败时退回镜像
                CLI
            auto_fetch_on_publish (bool): 发布版本时，还没有就绪制品的平台自动拉取
            effective (Union[Unset, bool]): 设置是否实际生效（只在响应中出现）；false 表示开关为 package 却不起作用，原因见 ineffective_reason
            ineffective_reason (Union[Unset, AgentPackageSettingsIneffectiveReason]): 不生效的原因（只在 effective 为 false
                时出现）；object_storage_not_configured 表示部署没有配置对象存储
            allow_tenant_override (Union[Unset, bool]): 允许租户在 Agent 制品策略中覆盖 Agent CLI 来源（第 243 项，默认 false：只有平台开关）。修改时省略表示不修改
            start_wait (Union[Unset, AgentPackageSettingsStartWait]): 节点上还没有缓存时启动等待下载的方式（第 248 项）：bounded（默认）最多等待
                start_wait_seconds，超时本次使用镜像 CLI、
                下载在后台继续；always 一直等到下载完成（受节点单个制品下载上限 30 分钟与 lifecycle.ensure_timeout 约束，超出时启动失败）；
                never 从不等待，只挂载已缓存的制品，下载在后台进行、下次启动生效。修改时省略表示不修改
            start_wait_seconds (Union[Unset, int]): bounded 时的等待上限（秒，默认 180）。修改时省略表示不修改
            compatible_fallback (Union[Unset, bool]): 解析出的版本与实例的 Runtime 不兼容时，选用通道中满足约束的最新发布版本（第 250 项，默认 false：使用镜像中的 CLI
                并告警）。
                租户可以在 Agent 制品策略中覆盖。修改时省略表示不修改
            gc_unreferenced_objects (Union[Unset, bool]): 周期任务删除对象存储中不再被任何制品记录引用的制品对象（第 251 项，默认 false：不回收）。正在上传或拉取的对象、24
                小时内
                写入的对象不删除；每轮删除写系统审计。修改时省略表示不修改
            fetch_verified_only (Union[Unset, bool]): 只允许为已验证（verified、published、deprecated）的版本拉取或上传制品（第 252 项，默认
                false）。修改时省略表示不修改
            fail_on_noncompliant_image (Union[Unset, bool]): 镜像结构不合规（SSH 节点上制品挂载点经镜像中的符号链接越出 rootfs）时让实例启动失败（第 262 项，默认
                false：跳过该制品，
                使用镜像中的 CLI）。Docker 节点由 Docker 在容器 rootfs 内解析挂载点，不受影响。修改时省略表示不修改
     """

    cli_source: AgentPackageSettingsCliSource
    auto_fetch_on_publish: bool
    effective: Union[Unset, bool] = UNSET
    ineffective_reason: Union[Unset, AgentPackageSettingsIneffectiveReason] = UNSET
    allow_tenant_override: Union[Unset, bool] = UNSET
    start_wait: Union[Unset, AgentPackageSettingsStartWait] = UNSET
    start_wait_seconds: Union[Unset, int] = UNSET
    compatible_fallback: Union[Unset, bool] = UNSET
    gc_unreferenced_objects: Union[Unset, bool] = UNSET
    fetch_verified_only: Union[Unset, bool] = UNSET
    fail_on_noncompliant_image: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        cli_source = self.cli_source.value

        auto_fetch_on_publish = self.auto_fetch_on_publish

        effective = self.effective

        ineffective_reason: Union[Unset, str] = UNSET
        if not isinstance(self.ineffective_reason, Unset):
            ineffective_reason = self.ineffective_reason.value


        allow_tenant_override = self.allow_tenant_override

        start_wait: Union[Unset, str] = UNSET
        if not isinstance(self.start_wait, Unset):
            start_wait = self.start_wait.value


        start_wait_seconds = self.start_wait_seconds

        compatible_fallback = self.compatible_fallback

        gc_unreferenced_objects = self.gc_unreferenced_objects

        fetch_verified_only = self.fetch_verified_only

        fail_on_noncompliant_image = self.fail_on_noncompliant_image


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "cli_source": cli_source,
            "auto_fetch_on_publish": auto_fetch_on_publish,
        })
        if effective is not UNSET:
            field_dict["effective"] = effective
        if ineffective_reason is not UNSET:
            field_dict["ineffective_reason"] = ineffective_reason
        if allow_tenant_override is not UNSET:
            field_dict["allow_tenant_override"] = allow_tenant_override
        if start_wait is not UNSET:
            field_dict["start_wait"] = start_wait
        if start_wait_seconds is not UNSET:
            field_dict["start_wait_seconds"] = start_wait_seconds
        if compatible_fallback is not UNSET:
            field_dict["compatible_fallback"] = compatible_fallback
        if gc_unreferenced_objects is not UNSET:
            field_dict["gc_unreferenced_objects"] = gc_unreferenced_objects
        if fetch_verified_only is not UNSET:
            field_dict["fetch_verified_only"] = fetch_verified_only
        if fail_on_noncompliant_image is not UNSET:
            field_dict["fail_on_noncompliant_image"] = fail_on_noncompliant_image

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        cli_source = AgentPackageSettingsCliSource(d.pop("cli_source"))




        auto_fetch_on_publish = d.pop("auto_fetch_on_publish")

        effective = d.pop("effective", UNSET)

        _ineffective_reason = d.pop("ineffective_reason", UNSET)
        ineffective_reason: Union[Unset, AgentPackageSettingsIneffectiveReason]
        if isinstance(_ineffective_reason,  Unset):
            ineffective_reason = UNSET
        else:
            ineffective_reason = AgentPackageSettingsIneffectiveReason(_ineffective_reason)




        allow_tenant_override = d.pop("allow_tenant_override", UNSET)

        _start_wait = d.pop("start_wait", UNSET)
        start_wait: Union[Unset, AgentPackageSettingsStartWait]
        if isinstance(_start_wait,  Unset):
            start_wait = UNSET
        else:
            start_wait = AgentPackageSettingsStartWait(_start_wait)




        start_wait_seconds = d.pop("start_wait_seconds", UNSET)

        compatible_fallback = d.pop("compatible_fallback", UNSET)

        gc_unreferenced_objects = d.pop("gc_unreferenced_objects", UNSET)

        fetch_verified_only = d.pop("fetch_verified_only", UNSET)

        fail_on_noncompliant_image = d.pop("fail_on_noncompliant_image", UNSET)

        agent_package_settings = cls(
            cli_source=cli_source,
            auto_fetch_on_publish=auto_fetch_on_publish,
            effective=effective,
            ineffective_reason=ineffective_reason,
            allow_tenant_override=allow_tenant_override,
            start_wait=start_wait,
            start_wait_seconds=start_wait_seconds,
            compatible_fallback=compatible_fallback,
            gc_unreferenced_objects=gc_unreferenced_objects,
            fetch_verified_only=fetch_verified_only,
            fail_on_noncompliant_image=fail_on_noncompliant_image,
        )


        agent_package_settings.additional_properties = d
        return agent_package_settings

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
