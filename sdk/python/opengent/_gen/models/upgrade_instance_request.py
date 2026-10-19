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

T = TypeVar("T", bound="UpgradeInstanceRequest")



@_attrs_define
class UpgradeInstanceRequest:
    """ 
        Attributes:
            runtime_version_id (Union[Unset, str]): 目标版本的 ID 或版本号；省略时为平台默认版本
     """

    runtime_version_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        runtime_version_id = self.runtime_version_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if runtime_version_id is not UNSET:
            field_dict["runtime_version_id"] = runtime_version_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        runtime_version_id = d.pop("runtime_version_id", UNSET)

        upgrade_instance_request = cls(
            runtime_version_id=runtime_version_id,
        )


        upgrade_instance_request.additional_properties = d
        return upgrade_instance_request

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
