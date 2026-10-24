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

from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxInstanceSettingsUpdate")



@_attrs_define
class SandboxInstanceSettingsUpdate:
    """ 
        Attributes:
            session_restart_notify_tenant_admins (Union[Unset, bool]):
            session_restart_warning_minutes (Union[Unset, int]):
            egress_reapply_on_startup (Union[Unset, bool]):
     """

    session_restart_notify_tenant_admins: Union[Unset, bool] = UNSET
    session_restart_warning_minutes: Union[Unset, int] = UNSET
    egress_reapply_on_startup: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        session_restart_notify_tenant_admins = self.session_restart_notify_tenant_admins

        session_restart_warning_minutes = self.session_restart_warning_minutes

        egress_reapply_on_startup = self.egress_reapply_on_startup


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if session_restart_notify_tenant_admins is not UNSET:
            field_dict["session_restart_notify_tenant_admins"] = session_restart_notify_tenant_admins
        if session_restart_warning_minutes is not UNSET:
            field_dict["session_restart_warning_minutes"] = session_restart_warning_minutes
        if egress_reapply_on_startup is not UNSET:
            field_dict["egress_reapply_on_startup"] = egress_reapply_on_startup

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        session_restart_notify_tenant_admins = d.pop("session_restart_notify_tenant_admins", UNSET)

        session_restart_warning_minutes = d.pop("session_restart_warning_minutes", UNSET)

        egress_reapply_on_startup = d.pop("egress_reapply_on_startup", UNSET)

        sandbox_instance_settings_update = cls(
            session_restart_notify_tenant_admins=session_restart_notify_tenant_admins,
            session_restart_warning_minutes=session_restart_warning_minutes,
            egress_reapply_on_startup=egress_reapply_on_startup,
        )


        sandbox_instance_settings_update.additional_properties = d
        return sandbox_instance_settings_update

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
