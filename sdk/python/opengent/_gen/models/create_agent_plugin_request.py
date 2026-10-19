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

from ..models.capability_mode import CapabilityMode
from ..models.create_agent_plugin_request_agent import CreateAgentPluginRequestAgent
from ..types import UNSET, Unset

T = TypeVar("T", bound="CreateAgentPluginRequest")



@_attrs_define
class CreateAgentPluginRequest:
    """ 
        Attributes:
            name (str):
            agent (CreateAgentPluginRequestAgent):
            description (Union[Unset, str]):
            mode (Union[Unset, CapabilityMode]): 下发方式：default 默认启用；optional 可选
     """

    name: str
    agent: CreateAgentPluginRequestAgent
    description: Union[Unset, str] = UNSET
    mode: Union[Unset, CapabilityMode] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        agent = self.agent.value

        description = self.description

        mode: Union[Unset, str] = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "agent": agent,
        })
        if description is not UNSET:
            field_dict["description"] = description
        if mode is not UNSET:
            field_dict["mode"] = mode

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        agent = CreateAgentPluginRequestAgent(d.pop("agent"))




        description = d.pop("description", UNSET)

        _mode = d.pop("mode", UNSET)
        mode: Union[Unset, CapabilityMode]
        if isinstance(_mode,  Unset):
            mode = UNSET
        else:
            mode = CapabilityMode(_mode)




        create_agent_plugin_request = cls(
            name=name,
            agent=agent,
            description=description,
            mode=mode,
        )


        create_agent_plugin_request.additional_properties = d
        return create_agent_plugin_request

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
