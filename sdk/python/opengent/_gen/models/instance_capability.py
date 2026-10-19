from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.capability_mode import CapabilityMode
from ..models.capability_type import CapabilityType
from ..models.instance_capability_source import InstanceCapabilitySource
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceCapability")



@_attrs_define
class InstanceCapability:
    """ 
        Attributes:
            capability_type (CapabilityType):
            capability_id (str):
            name (str):
            source (InstanceCapabilitySource):
            mode (CapabilityMode): 下发方式：default 默认启用；optional 可选
            enabled (bool):
            member_set (bool): 成员是否设置过（否则跟随下发方式）
            version (int): Skill 与插件为当前版本号，MCP 为配置版本
     """

    capability_type: CapabilityType
    capability_id: str
    name: str
    source: InstanceCapabilitySource
    mode: CapabilityMode
    enabled: bool
    member_set: bool
    version: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        capability_type = self.capability_type.value

        capability_id = self.capability_id

        name = self.name

        source = self.source.value

        mode = self.mode.value

        enabled = self.enabled

        member_set = self.member_set

        version = self.version


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "capability_type": capability_type,
            "capability_id": capability_id,
            "name": name,
            "source": source,
            "mode": mode,
            "enabled": enabled,
            "member_set": member_set,
            "version": version,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        capability_type = CapabilityType(d.pop("capability_type"))




        capability_id = d.pop("capability_id")

        name = d.pop("name")

        source = InstanceCapabilitySource(d.pop("source"))




        mode = CapabilityMode(d.pop("mode"))




        enabled = d.pop("enabled")

        member_set = d.pop("member_set")

        version = d.pop("version")

        instance_capability = cls(
            capability_type=capability_type,
            capability_id=capability_id,
            name=name,
            source=source,
            mode=mode,
            enabled=enabled,
            member_set=member_set,
            version=version,
        )


        instance_capability.additional_properties = d
        return instance_capability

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
