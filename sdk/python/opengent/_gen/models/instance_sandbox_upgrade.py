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

from ..models.instance_sandbox_upgrade_apply import InstanceSandboxUpgradeApply
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceSandboxUpgrade")



@_attrs_define
class InstanceSandboxUpgrade:
    """ 沙箱仍运行原来的 Runtime 版本或镜像（D-084，确认事项 145）：实例的 `runtime_version_id` / 镜像（或待生效的变更）在
    沙箱重新创建后才实际运行。`apply` 是租户策略 `sandbox_upgrade_apply`：`on_rebuild` 时需要 `:rebuild`，`auto_rebuild`
    时下一次启动、唤醒或重启会自动改为受保护的重建。

        Attributes:
            apply (InstanceSandboxUpgradeApply):
            sandbox_runtime_version_id (Union[Unset, str]): 当前沙箱创建时的 Runtime 版本（升级前已有的旧沙箱可能没有记录，省略）
     """

    apply: InstanceSandboxUpgradeApply
    sandbox_runtime_version_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        apply = self.apply.value

        sandbox_runtime_version_id = self.sandbox_runtime_version_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "apply": apply,
        })
        if sandbox_runtime_version_id is not UNSET:
            field_dict["sandbox_runtime_version_id"] = sandbox_runtime_version_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        apply = InstanceSandboxUpgradeApply(d.pop("apply"))




        sandbox_runtime_version_id = d.pop("sandbox_runtime_version_id", UNSET)

        instance_sandbox_upgrade = cls(
            apply=apply,
            sandbox_runtime_version_id=sandbox_runtime_version_id,
        )


        instance_sandbox_upgrade.additional_properties = d
        return instance_sandbox_upgrade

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
