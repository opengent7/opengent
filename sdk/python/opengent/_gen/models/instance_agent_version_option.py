import datetime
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
from dateutil.parser import isoparse

from ..models.instance_agent_version_option_channel import (
    InstanceAgentVersionOptionChannel,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceAgentVersionOption")



@_attrs_define
class InstanceAgentVersionOption:
    """ 
        Attributes:
            version (str):
            channel (InstanceAgentVersionOptionChannel):
            ready (bool): 是否已有就绪的制品；没有时实例启动会使用镜像中的 CLI 并发出实例警告 `agent_package_unavailable`
            released_at (Union[Unset, datetime.datetime]):
     """

    version: str
    channel: InstanceAgentVersionOptionChannel
    ready: bool
    released_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        version = self.version

        channel = self.channel.value

        ready = self.ready

        released_at: Union[Unset, str] = UNSET
        if not isinstance(self.released_at, Unset):
            released_at = self.released_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "version": version,
            "channel": channel,
            "ready": ready,
        })
        if released_at is not UNSET:
            field_dict["released_at"] = released_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        version = d.pop("version")

        channel = InstanceAgentVersionOptionChannel(d.pop("channel"))




        ready = d.pop("ready")

        _released_at = d.pop("released_at", UNSET)
        released_at: Union[Unset, datetime.datetime]
        if isinstance(_released_at,  Unset):
            released_at = UNSET
        else:
            released_at = isoparse(_released_at)




        instance_agent_version_option = cls(
            version=version,
            channel=channel,
            ready=ready,
            released_at=released_at,
        )


        instance_agent_version_option.additional_properties = d
        return instance_agent_version_option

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
