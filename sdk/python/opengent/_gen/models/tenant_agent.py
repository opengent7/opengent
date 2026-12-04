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

from ..models.tenant_agent_channel import TenantAgentChannel
from ..models.tenant_agent_kind import TenantAgentKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantAgent")



@_attrs_define
class TenantAgent:
    """ 租户对 Agent 的启用与固定版本。内置 Agent 恒为启用、不能固定版本；ACP Agent 默认未启用。

        Attributes:
            agent_key (str):
            kind (TenantAgentKind):
            display_name (str):
            enabled (bool):
            provider_available (bool): 租户是否已配置可供该 Agent 使用的模型来源（开启 `instance_model_gateway`
                时检查已发布的对应协议模型路由组，关闭时检查单连接模型供应商；内置 Agent 恒为 true）；为 false 时启用后实例中也不会出现
            pinned_version (Union[Unset, str]): 固定的版本号；省略表示跟随通道（内置 Agent 为 `channel`，ACP Agent 为 stable）的最新发布版本
            channel (Union[Unset, TenantAgentChannel]): 内置 Agent 没有固定版本时跟随的通道（默认 stable；beta 通道没有发布版本时取 stable）。ACP Agent 总是
                stable
            effective_version (Union[Unset, str]): 实际使用的版本；省略表示当前没有可用版本。ACP Agent：没有已发布的 stable 版本，或固定的版本已被拉黑。内置 Agent：只在平台的
                Agent CLI 来源为 `package` 时使用（否则使用 Runtime 镜像预装的 CLI）；固定的版本被拉黑时退回通道推荐版本
            required_provider_type (Union[Unset, str]): ACP Agent 所需的模型供应商类型
            updated_at (Union[Unset, datetime.datetime]):
     """

    agent_key: str
    kind: TenantAgentKind
    display_name: str
    enabled: bool
    provider_available: bool
    pinned_version: Union[Unset, str] = UNSET
    channel: Union[Unset, TenantAgentChannel] = UNSET
    effective_version: Union[Unset, str] = UNSET
    required_provider_type: Union[Unset, str] = UNSET
    updated_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        agent_key = self.agent_key

        kind = self.kind.value

        display_name = self.display_name

        enabled = self.enabled

        provider_available = self.provider_available

        pinned_version = self.pinned_version

        channel: Union[Unset, str] = UNSET
        if not isinstance(self.channel, Unset):
            channel = self.channel.value


        effective_version = self.effective_version

        required_provider_type = self.required_provider_type

        updated_at: Union[Unset, str] = UNSET
        if not isinstance(self.updated_at, Unset):
            updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "agent_key": agent_key,
            "kind": kind,
            "display_name": display_name,
            "enabled": enabled,
            "provider_available": provider_available,
        })
        if pinned_version is not UNSET:
            field_dict["pinned_version"] = pinned_version
        if channel is not UNSET:
            field_dict["channel"] = channel
        if effective_version is not UNSET:
            field_dict["effective_version"] = effective_version
        if required_provider_type is not UNSET:
            field_dict["required_provider_type"] = required_provider_type
        if updated_at is not UNSET:
            field_dict["updated_at"] = updated_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        agent_key = d.pop("agent_key")

        kind = TenantAgentKind(d.pop("kind"))




        display_name = d.pop("display_name")

        enabled = d.pop("enabled")

        provider_available = d.pop("provider_available")

        pinned_version = d.pop("pinned_version", UNSET)

        _channel = d.pop("channel", UNSET)
        channel: Union[Unset, TenantAgentChannel]
        if isinstance(_channel,  Unset):
            channel = UNSET
        else:
            channel = TenantAgentChannel(_channel)




        effective_version = d.pop("effective_version", UNSET)

        required_provider_type = d.pop("required_provider_type", UNSET)

        _updated_at = d.pop("updated_at", UNSET)
        updated_at: Union[Unset, datetime.datetime]
        if isinstance(_updated_at,  Unset):
            updated_at = UNSET
        else:
            updated_at = isoparse(_updated_at)




        tenant_agent = cls(
            agent_key=agent_key,
            kind=kind,
            display_name=display_name,
            enabled=enabled,
            provider_available=provider_available,
            pinned_version=pinned_version,
            channel=channel,
            effective_version=effective_version,
            required_provider_type=required_provider_type,
            updated_at=updated_at,
        )


        tenant_agent.additional_properties = d
        return tenant_agent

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
