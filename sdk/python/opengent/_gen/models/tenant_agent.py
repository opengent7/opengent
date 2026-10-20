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
            provider_available (bool): 租户是否已配置所需类型的模型供应商（内置 Agent 恒为 true）；为 false 时启用后实例中也不会出现
            pinned_version (Union[Unset, str]): 固定的版本号；省略表示跟随 stable 通道的最新发布版本
            effective_version (Union[Unset, str]): ACP Agent 实际使用的版本；省略表示当前没有可用版本（没有已发布的 stable 版本，或固定的版本已被拉黑）。内置 Agent 的版本由
                Runtime 镜像决定，不返回
            required_provider_type (Union[Unset, str]): ACP Agent 所需的模型供应商类型
            updated_at (Union[Unset, datetime.datetime]):
     """

    agent_key: str
    kind: TenantAgentKind
    display_name: str
    enabled: bool
    provider_available: bool
    pinned_version: Union[Unset, str] = UNSET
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
