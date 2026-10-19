from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.mcp_stdio_install_type import McpStdioInstallType
from ..types import UNSET, Unset

T = TypeVar("T", bound="McpStdioInstall")



@_attrs_define
class McpStdioInstall:
    """ 
        Attributes:
            type_ (McpStdioInstallType):
            package (str):
            version (str): 固定版本号
     """

    type_: McpStdioInstallType
    package: str
    version: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        type_ = self.type_.value

        package = self.package

        version = self.version


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "type": type_,
            "package": package,
            "version": version,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        type_ = McpStdioInstallType(d.pop("type"))




        package = d.pop("package")

        version = d.pop("version")

        mcp_stdio_install = cls(
            type_=type_,
            package=package,
            version=version,
        )


        mcp_stdio_install.additional_properties = d
        return mcp_stdio_install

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
