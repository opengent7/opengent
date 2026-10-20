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
  from ..models.agent_packages import AgentPackages





T = TypeVar("T", bound="CreateAgentVersionRequest")



@_attrs_define
class CreateAgentVersionRequest:
    """ 
        Attributes:
            version (str):
            compatible_runtime (Union[Unset, str]):
            packages (Union[Unset, AgentPackages]): ACP 版本固定的制品，`npm` 与 `binary` 二选一（M6 A1）。
                npm：`npm` 为精确的 `<包名>@<版本>`（包名与条目一致、版本与本版本一致），`integrity` 为 npm registry 的 `dist.integrity`（sha512）。
                binary：按平台记录 https 下载地址、必填的 `sha256` 与解压后的命令相对路径。内置 Agent 不接受制品。
     """

    version: str
    compatible_runtime: Union[Unset, str] = UNSET
    packages: Union[Unset, 'AgentPackages'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.agent_packages import AgentPackages
        version = self.version

        compatible_runtime = self.compatible_runtime

        packages: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.packages, Unset):
            packages = self.packages.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "version": version,
        })
        if compatible_runtime is not UNSET:
            field_dict["compatible_runtime"] = compatible_runtime
        if packages is not UNSET:
            field_dict["packages"] = packages

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_packages import AgentPackages
        d = dict(src_dict)
        version = d.pop("version")

        compatible_runtime = d.pop("compatible_runtime", UNSET)

        _packages = d.pop("packages", UNSET)
        packages: Union[Unset, AgentPackages]
        if isinstance(_packages,  Unset):
            packages = UNSET
        else:
            packages = AgentPackages.from_dict(_packages)




        create_agent_version_request = cls(
            version=version,
            compatible_runtime=compatible_runtime,
            packages=packages,
        )


        create_agent_version_request.additional_properties = d
        return create_agent_version_request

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
