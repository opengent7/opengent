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

from ..models.sandbox_driver_settings_hidden_drivers_item import (
    SandboxDriverSettingsHiddenDriversItem,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxDriverSettings")



@_attrs_define
class SandboxDriverSettings:
    """ 平台提供哪些沙箱驱动（第 119、126 项）。记录隐藏的驱动：将来新注册的驱动默认提供。读取时忽略未知的驱动名。

        Attributes:
            hidden_drivers (list[SandboxDriverSettingsHiddenDriversItem]): 不提供给新目标的驱动（空数组为全部提供，默认）
            registered_drivers (Union[Unset, list[str]]): 部署中注册的驱动
     """

    hidden_drivers: list[SandboxDriverSettingsHiddenDriversItem]
    registered_drivers: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        hidden_drivers = []
        for hidden_drivers_item_data in self.hidden_drivers:
            hidden_drivers_item = hidden_drivers_item_data.value
            hidden_drivers.append(hidden_drivers_item)



        registered_drivers: Union[Unset, list[str]] = UNSET
        if not isinstance(self.registered_drivers, Unset):
            registered_drivers = self.registered_drivers




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "hidden_drivers": hidden_drivers,
        })
        if registered_drivers is not UNSET:
            field_dict["registered_drivers"] = registered_drivers

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        hidden_drivers = []
        _hidden_drivers = d.pop("hidden_drivers")
        for hidden_drivers_item_data in (_hidden_drivers):
            hidden_drivers_item = SandboxDriverSettingsHiddenDriversItem(hidden_drivers_item_data)



            hidden_drivers.append(hidden_drivers_item)


        registered_drivers = cast(list[str], d.pop("registered_drivers", UNSET))


        sandbox_driver_settings = cls(
            hidden_drivers=hidden_drivers,
            registered_drivers=registered_drivers,
        )


        sandbox_driver_settings.additional_properties = d
        return sandbox_driver_settings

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
