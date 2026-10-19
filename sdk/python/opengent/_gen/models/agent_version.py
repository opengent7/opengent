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

from ..models.agent_version_channel import AgentVersionChannel
from ..models.agent_version_status import AgentVersionStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentVersion")



@_attrs_define
class AgentVersion:
    """ 
        Attributes:
            id (str):
            agent_key (str):
            version (str):
            status (AgentVersionStatus):
            compatible_runtime (str): 兼容的 Runtime 版本范围，例如 ">=rt-1.0.0"
            blocked_reason (str):
            created_at (datetime.datetime):
            channel (Union[Unset, AgentVersionChannel]):
            released_at (Union[Unset, datetime.datetime]):
     """

    id: str
    agent_key: str
    version: str
    status: AgentVersionStatus
    compatible_runtime: str
    blocked_reason: str
    created_at: datetime.datetime
    channel: Union[Unset, AgentVersionChannel] = UNSET
    released_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        agent_key = self.agent_key

        version = self.version

        status = self.status.value

        compatible_runtime = self.compatible_runtime

        blocked_reason = self.blocked_reason

        created_at = self.created_at.isoformat()

        channel: Union[Unset, str] = UNSET
        if not isinstance(self.channel, Unset):
            channel = self.channel.value


        released_at: Union[Unset, str] = UNSET
        if not isinstance(self.released_at, Unset):
            released_at = self.released_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "agent_key": agent_key,
            "version": version,
            "status": status,
            "compatible_runtime": compatible_runtime,
            "blocked_reason": blocked_reason,
            "created_at": created_at,
        })
        if channel is not UNSET:
            field_dict["channel"] = channel
        if released_at is not UNSET:
            field_dict["released_at"] = released_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        agent_key = d.pop("agent_key")

        version = d.pop("version")

        status = AgentVersionStatus(d.pop("status"))




        compatible_runtime = d.pop("compatible_runtime")

        blocked_reason = d.pop("blocked_reason")

        created_at = isoparse(d.pop("created_at"))




        _channel = d.pop("channel", UNSET)
        channel: Union[Unset, AgentVersionChannel]
        if isinstance(_channel,  Unset):
            channel = UNSET
        else:
            channel = AgentVersionChannel(_channel)




        _released_at = d.pop("released_at", UNSET)
        released_at: Union[Unset, datetime.datetime]
        if isinstance(_released_at,  Unset):
            released_at = UNSET
        else:
            released_at = isoparse(_released_at)




        agent_version = cls(
            id=id,
            agent_key=agent_key,
            version=version,
            status=status,
            compatible_runtime=compatible_runtime,
            blocked_reason=blocked_reason,
            created_at=created_at,
            channel=channel,
            released_at=released_at,
        )


        agent_version.additional_properties = d
        return agent_version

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
