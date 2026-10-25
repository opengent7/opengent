from collections.abc import Mapping
from typing import (
  TYPE_CHECKING,
  Any,
  BinaryIO,
  Generator,
  Optional,
  TextIO,
  TypeVar,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.instance_agent_version_option import InstanceAgentVersionOption





T = TypeVar("T", bound="InstanceAgentVersionOptions")



@_attrs_define
class InstanceAgentVersionOptions:
    """ 
        Attributes:
            agent_key (str):  Example: claude-code.
            display_name (str):  Example: Claude Code.
            selected_version (str): 成员当前的选择（`agent_versions`）；没有选择时为空。可能已不在 `versions` 中（之后被弃用、拉黑或不再兼容）
            default_version (str): 不选择时使用的版本（租户的固定版本或通道推荐版本，按租户的不兼容回退设置）；没有可用的发布版本时为空
            versions (list['InstanceAgentVersionOption']):
     """

    agent_key: str
    display_name: str
    selected_version: str
    default_version: str
    versions: list['InstanceAgentVersionOption']
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_agent_version_option import InstanceAgentVersionOption
        agent_key = self.agent_key

        display_name = self.display_name

        selected_version = self.selected_version

        default_version = self.default_version

        versions = []
        for versions_item_data in self.versions:
            versions_item = versions_item_data.to_dict()
            versions.append(versions_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "agent_key": agent_key,
            "display_name": display_name,
            "selected_version": selected_version,
            "default_version": default_version,
            "versions": versions,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_agent_version_option import InstanceAgentVersionOption
        d = dict(src_dict)
        agent_key = d.pop("agent_key")

        display_name = d.pop("display_name")

        selected_version = d.pop("selected_version")

        default_version = d.pop("default_version")

        versions = []
        _versions = d.pop("versions")
        for versions_item_data in (_versions):
            versions_item = InstanceAgentVersionOption.from_dict(versions_item_data)



            versions.append(versions_item)


        instance_agent_version_options = cls(
            agent_key=agent_key,
            display_name=display_name,
            selected_version=selected_version,
            default_version=default_version,
            versions=versions,
        )


        instance_agent_version_options.additional_properties = d
        return instance_agent_version_options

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
