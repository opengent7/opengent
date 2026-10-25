from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.agent_package_settings_cli_source import AgentPackageSettingsCliSource
from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentPackageSettings")



@_attrs_define
class AgentPackageSettings:
    """ 
        Attributes:
            cli_source (AgentPackageSettingsCliSource): Agent CLI 来源：image 使用 Runtime 镜像预装的 CLI（默认）；package 按版本挂载制品，失败时退回镜像
                CLI
            auto_fetch_on_publish (bool): 发布版本时，还没有就绪制品的平台自动拉取
     """

    cli_source: AgentPackageSettingsCliSource
    auto_fetch_on_publish: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        cli_source = self.cli_source.value

        auto_fetch_on_publish = self.auto_fetch_on_publish


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "cli_source": cli_source,
            "auto_fetch_on_publish": auto_fetch_on_publish,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        cli_source = AgentPackageSettingsCliSource(d.pop("cli_source"))




        auto_fetch_on_publish = d.pop("auto_fetch_on_publish")

        agent_package_settings = cls(
            cli_source=cli_source,
            auto_fetch_on_publish=auto_fetch_on_publish,
        )


        agent_package_settings.additional_properties = d
        return agent_package_settings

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
