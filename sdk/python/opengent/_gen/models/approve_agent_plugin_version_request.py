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

from ..types import UNSET, Unset

T = TypeVar("T", bound="ApproveAgentPluginVersionRequest")



@_attrs_define
class ApproveAgentPluginVersionRequest:
    """ 
        Attributes:
            allow_domains (Union[Unset, list[str]]):
     """

    allow_domains: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        allow_domains: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allow_domains, Unset):
            allow_domains = self.allow_domains




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if allow_domains is not UNSET:
            field_dict["allow_domains"] = allow_domains

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        allow_domains = cast(list[str], d.pop("allow_domains", UNSET))


        approve_agent_plugin_version_request = cls(
            allow_domains=allow_domains,
        )


        approve_agent_plugin_version_request.additional_properties = d
        return approve_agent_plugin_version_request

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
