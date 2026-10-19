from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.publish_agent_version_request_channel import (
    PublishAgentVersionRequestChannel,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="PublishAgentVersionRequest")



@_attrs_define
class PublishAgentVersionRequest:
    """ 
        Attributes:
            channel (PublishAgentVersionRequestChannel):
     """

    channel: PublishAgentVersionRequestChannel
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        channel = self.channel.value


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "channel": channel,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        channel = PublishAgentVersionRequestChannel(d.pop("channel"))




        publish_agent_version_request = cls(
            channel=channel,
        )


        publish_agent_version_request.additional_properties = d
        return publish_agent_version_request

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
