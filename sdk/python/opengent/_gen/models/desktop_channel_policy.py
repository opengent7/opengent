from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.desktop_channel import DesktopChannel
from ..types import UNSET, Unset

T = TypeVar("T", bound="DesktopChannelPolicy")



@_attrs_define
class DesktopChannelPolicy:
    """ 
        Attributes:
            recommended_version (str):  Example: 1.2.0.
            minimum_version (str):  Example: 1.0.0.
            channel (DesktopChannel):  Example: stable.
            update_url (str):  Example: /downloads/desktop/stable/.
     """

    recommended_version: str
    minimum_version: str
    channel: DesktopChannel
    update_url: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        recommended_version = self.recommended_version

        minimum_version = self.minimum_version

        channel = self.channel.value

        update_url = self.update_url


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "recommended_version": recommended_version,
            "minimum_version": minimum_version,
            "channel": channel,
            "update_url": update_url,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        recommended_version = d.pop("recommended_version")

        minimum_version = d.pop("minimum_version")

        channel = DesktopChannel(d.pop("channel"))




        update_url = d.pop("update_url")

        desktop_channel_policy = cls(
            recommended_version=recommended_version,
            minimum_version=minimum_version,
            channel=channel,
            update_url=update_url,
        )


        desktop_channel_policy.additional_properties = d
        return desktop_channel_policy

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
