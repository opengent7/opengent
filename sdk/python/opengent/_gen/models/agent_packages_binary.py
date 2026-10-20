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
  from ..models.agent_binary_package import AgentBinaryPackage





T = TypeVar("T", bound="AgentPackagesBinary")



@_attrs_define
class AgentPackagesBinary:
    """ 键为 `linux-x64` 或 `linux-arm64`

     """

    additional_properties: dict[str, 'AgentBinaryPackage'] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.agent_binary_package import AgentBinaryPackage
        
        field_dict: dict[str, Any] = {}
        for prop_name, prop in self.additional_properties.items():
            field_dict[prop_name] = prop.to_dict()


        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_binary_package import AgentBinaryPackage
        d = dict(src_dict)
        agent_packages_binary = cls(
        )


        additional_properties = {}
        for prop_name, prop_dict in d.items():
            additional_property = AgentBinaryPackage.from_dict(prop_dict)



            additional_properties[prop_name] = additional_property

        agent_packages_binary.additional_properties = additional_properties
        return agent_packages_binary

    @property
    def additional_keys(self) -> list[str]:
        return list(self.additional_properties.keys())

    def __getitem__(self, key: str) -> 'AgentBinaryPackage':
        return self.additional_properties[key]

    def __setitem__(self, key: str, value: 'AgentBinaryPackage') -> None:
        self.additional_properties[key] = value

    def __delitem__(self, key: str) -> None:
        del self.additional_properties[key]

    def __contains__(self, key: str) -> bool:
        return key in self.additional_properties
