from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentBinaryPackage")



@_attrs_define
class AgentBinaryPackage:
    """ 
        Attributes:
            url (str): https 下载地址
            sha256 (str): 64 位小写十六进制
            command (str): 解压后可执行文件的相对路径
     """

    url: str
    sha256: str
    command: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        url = self.url

        sha256 = self.sha256

        command = self.command


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "url": url,
            "sha256": sha256,
            "command": command,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        url = d.pop("url")

        sha256 = d.pop("sha256")

        command = d.pop("command")

        agent_binary_package = cls(
            url=url,
            sha256=sha256,
            command=command,
        )


        agent_binary_package.additional_properties = d
        return agent_binary_package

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
