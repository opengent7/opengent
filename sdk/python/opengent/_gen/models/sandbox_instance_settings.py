from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxInstanceSettings")



@_attrs_define
class SandboxInstanceSettings:
    """ 
        Attributes:
            session_restart_notify_tenant_admins (bool): 沙箱单次运行上限前的强制重启（实例警告 `platform_session_limit`）除了通知实例所有者，也给租户管理员发站内通知
                （确认事项 137，默认 false）。空闲时的计划内重启只写审计，不通知。
            session_restart_warning_minutes (int): 强制重启前多少分钟提前提醒所有者（实例警告 `platform_session_restart_soon` 与站内通知，每次运行最多一次；确认事项
                137）。
                0（默认）为不提醒。提醒时间超过计划内重启窗口时，从窗口开始时提醒。
            egress_reapply_on_startup (bool): 控制面启动约 1 分钟后，对出站方式为 tunnel 的沙箱目标上运行中的沙箱重新下发一次当前的出站规则（与机器详情的
                `reapplyTargetSandboxEgress` 相同，写系统审计；确认事项 106，默认 false）。每次启动都会执行，处理完存量沙箱后可以关闭。
     """

    session_restart_notify_tenant_admins: bool
    session_restart_warning_minutes: int
    egress_reapply_on_startup: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        session_restart_notify_tenant_admins = self.session_restart_notify_tenant_admins

        session_restart_warning_minutes = self.session_restart_warning_minutes

        egress_reapply_on_startup = self.egress_reapply_on_startup


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "session_restart_notify_tenant_admins": session_restart_notify_tenant_admins,
            "session_restart_warning_minutes": session_restart_warning_minutes,
            "egress_reapply_on_startup": egress_reapply_on_startup,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        session_restart_notify_tenant_admins = d.pop("session_restart_notify_tenant_admins")

        session_restart_warning_minutes = d.pop("session_restart_warning_minutes")

        egress_reapply_on_startup = d.pop("egress_reapply_on_startup")

        sandbox_instance_settings = cls(
            session_restart_notify_tenant_admins=session_restart_notify_tenant_admins,
            session_restart_warning_minutes=session_restart_warning_minutes,
            egress_reapply_on_startup=egress_reapply_on_startup,
        )


        sandbox_instance_settings.additional_properties = d
        return sandbox_instance_settings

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
