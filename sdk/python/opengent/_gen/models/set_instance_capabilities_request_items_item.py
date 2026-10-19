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

from ..models.capability_type import CapabilityType
from ..types import UNSET, Unset

T = TypeVar("T", bound="SetInstanceCapabilitiesRequestItemsItem")



@_attrs_define
class SetInstanceCapabilitiesRequestItemsItem:
    """ 
        Attributes:
            capability_type (CapabilityType):
            capability_id (str):
            enabled (Union[Unset, bool]): 缺省表示恢复为下发方式的默认值
     """

    capability_type: CapabilityType
    capability_id: str
    enabled: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        capability_type = self.capability_type.value

        capability_id = self.capability_id

        enabled = self.enabled


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "capability_type": capability_type,
            "capability_id": capability_id,
        })
        if enabled is not UNSET:
            field_dict["enabled"] = enabled

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        capability_type = CapabilityType(d.pop("capability_type"))




        capability_id = d.pop("capability_id")

        enabled = d.pop("enabled", UNSET)

        set_instance_capabilities_request_items_item = cls(
            capability_type=capability_type,
            capability_id=capability_id,
            enabled=enabled,
        )


        set_instance_capabilities_request_items_item.additional_properties = d
        return set_instance_capabilities_request_items_item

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
