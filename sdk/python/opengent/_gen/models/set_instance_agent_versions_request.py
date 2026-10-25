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
  from ..models.instance_agent_versions import InstanceAgentVersions





T = TypeVar("T", bound="SetInstanceAgentVersionsRequest")



@_attrs_define
class SetInstanceAgentVersionsRequest:
    """ 
        Attributes:
            agent_versions (InstanceAgentVersions): 成员为实例选择的内置 Agent 版本（第 249 项）：键是 Agent 的 key（`claude-
                code`、`codex`），值是已发布的版本号；空字符串表示不选择。
     """

    agent_versions: 'InstanceAgentVersions'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_agent_versions import InstanceAgentVersions
        agent_versions = self.agent_versions.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "agent_versions": agent_versions,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_agent_versions import InstanceAgentVersions
        d = dict(src_dict)
        agent_versions = InstanceAgentVersions.from_dict(d.pop("agent_versions"))




        set_instance_agent_versions_request = cls(
            agent_versions=agent_versions,
        )


        set_instance_agent_versions_request.additional_properties = d
        return set_instance_agent_versions_request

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
