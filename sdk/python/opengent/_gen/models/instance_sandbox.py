from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.instance_sandbox_wake import InstanceSandboxWake
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceSandbox")



@_attrs_define
class InstanceSandbox:
    """ 实例所在沙箱平台目标对成员可见的提示（只对位于沙箱目标（`type=sandbox`）上的实例给出，其他实例省略）。按目标驱动的能力
    计算，不暴露目标的其他配置：目标未分配给实例所在项目、成员无权查看目标时也给出。实例可见的角色（含所有者）都能读取。

        Attributes:
            wake (InstanceSandboxWake): 唤醒方式：`cold` 表示目标休眠时停止沙箱（能力 `hibernate=stop`，例如 Daytona、Vercel），唤醒是冷启动——文件保留，
                运行中的进程与终端会重启；`warm` 表示休眠为平台暂停（`hibernate=pause`），唤醒后进程保留。
                 Example: cold.
     """

    wake: InstanceSandboxWake
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        wake = self.wake.value


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "wake": wake,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        wake = InstanceSandboxWake(d.pop("wake"))




        instance_sandbox = cls(
            wake=wake,
        )


        instance_sandbox.additional_properties = d
        return instance_sandbox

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
