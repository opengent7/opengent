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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.agent_packages_binary import AgentPackagesBinary





T = TypeVar("T", bound="AgentPackages")



@_attrs_define
class AgentPackages:
    """ ACP 版本固定的制品，`npm` 与 `binary` 二选一（M6 A1）。
    npm：`npm` 为精确的 `<包名>@<版本>`（包名与条目一致、版本与本版本一致），`integrity` 为 npm registry 的 `dist.integrity`（sha512）。
    binary：按平台记录 https 下载地址、必填的 `sha256` 与解压后的命令相对路径。内置 Agent 不接受制品。

        Attributes:
            npm (Union[Unset, str]):  Example: @qwen-code/qwen-code@0.5.0.
            integrity (Union[Unset, str]):  Example: sha512-AAAA…==.
            binary (Union[Unset, AgentPackagesBinary]): 键为 `linux-x64` 或 `linux-arm64`
     """

    npm: Union[Unset, str] = UNSET
    integrity: Union[Unset, str] = UNSET
    binary: Union[Unset, 'AgentPackagesBinary'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.agent_packages_binary import AgentPackagesBinary
        npm = self.npm

        integrity = self.integrity

        binary: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.binary, Unset):
            binary = self.binary.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if npm is not UNSET:
            field_dict["npm"] = npm
        if integrity is not UNSET:
            field_dict["integrity"] = integrity
        if binary is not UNSET:
            field_dict["binary"] = binary

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_packages_binary import AgentPackagesBinary
        d = dict(src_dict)
        npm = d.pop("npm", UNSET)

        integrity = d.pop("integrity", UNSET)

        _binary = d.pop("binary", UNSET)
        binary: Union[Unset, AgentPackagesBinary]
        if isinstance(_binary,  Unset):
            binary = UNSET
        else:
            binary = AgentPackagesBinary.from_dict(_binary)




        agent_packages = cls(
            npm=npm,
            integrity=integrity,
            binary=binary,
        )


        agent_packages.additional_properties = d
        return agent_packages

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
