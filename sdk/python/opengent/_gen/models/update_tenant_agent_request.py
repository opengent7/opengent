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

T = TypeVar("T", bound="UpdateTenantAgentRequest")



@_attrs_define
class UpdateTenantAgentRequest:
    """ 省略的字段不修改。

        Attributes:
            enabled (Union[Unset, bool]):
            pinned_version (Union[Unset, str]): 固定到已发布的版本；空字符串表示取消固定（跟随 stable 通道）
     """

    enabled: Union[Unset, bool] = UNSET
    pinned_version: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        enabled = self.enabled

        pinned_version = self.pinned_version


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if pinned_version is not UNSET:
            field_dict["pinned_version"] = pinned_version

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        enabled = d.pop("enabled", UNSET)

        pinned_version = d.pop("pinned_version", UNSET)

        update_tenant_agent_request = cls(
            enabled=enabled,
            pinned_version=pinned_version,
        )


        update_tenant_agent_request.additional_properties = d
        return update_tenant_agent_request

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
