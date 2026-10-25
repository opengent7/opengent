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

from ..models.update_tenant_agent_request_channel import UpdateTenantAgentRequestChannel
from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateTenantAgentRequest")



@_attrs_define
class UpdateTenantAgentRequest:
    """ 省略的字段不修改。

        Attributes:
            enabled (Union[Unset, bool]):
            pinned_version (Union[Unset, str]): 固定到已发布的版本；空字符串表示取消固定（跟随通道）
            channel (Union[Unset, UpdateTenantAgentRequestChannel]): 内置 Agent 没有固定版本时跟随的通道；ACP Agent 不接受
     """

    enabled: Union[Unset, bool] = UNSET
    pinned_version: Union[Unset, str] = UNSET
    channel: Union[Unset, UpdateTenantAgentRequestChannel] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        enabled = self.enabled

        pinned_version = self.pinned_version

        channel: Union[Unset, str] = UNSET
        if not isinstance(self.channel, Unset):
            channel = self.channel.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if enabled is not UNSET:
            field_dict["enabled"] = enabled
        if pinned_version is not UNSET:
            field_dict["pinned_version"] = pinned_version
        if channel is not UNSET:
            field_dict["channel"] = channel

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        enabled = d.pop("enabled", UNSET)

        pinned_version = d.pop("pinned_version", UNSET)

        _channel = d.pop("channel", UNSET)
        channel: Union[Unset, UpdateTenantAgentRequestChannel]
        if isinstance(_channel,  Unset):
            channel = UNSET
        else:
            channel = UpdateTenantAgentRequestChannel(_channel)




        update_tenant_agent_request = cls(
            enabled=enabled,
            pinned_version=pinned_version,
            channel=channel,
        )


        update_tenant_agent_request.additional_properties = d
        return update_tenant_agent_request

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
