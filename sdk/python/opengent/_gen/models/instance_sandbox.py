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

from ..models.instance_sandbox_wake import InstanceSandboxWake
from ..models.sandbox_upgrade_apply import SandboxUpgradeApply
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.instance_sandbox_upgrade import InstanceSandboxUpgrade





T = TypeVar("T", bound="InstanceSandbox")



@_attrs_define
class InstanceSandbox:
    """ 实例所在沙箱平台目标对成员可见的提示（只对位于沙箱目标（`type=sandbox`）上的实例给出，其他实例省略）。按目标驱动的能力
    计算，不暴露目标的其他配置：目标未分配给实例所在项目、成员无权查看目标时也给出。实例可见的角色（含所有者）都能读取。

        Attributes:
            wake (InstanceSandboxWake): 唤醒方式：`cold` 表示目标休眠时停止沙箱（能力 `hibernate=stop`，例如 Daytona、Vercel），唤醒是冷启动——文件保留，
                运行中的进程与终端会重启；`warm` 表示休眠为平台暂停（`hibernate=pause`），唤醒后进程保留。
                 Example: cold.
            upgrade_apply (SandboxUpgradeApply): 这台沙箱实例上 `:upgrade`（换 Runtime 版本或镜像）的生效方式，即实例所在租户的策略
                `sandbox_upgrade_apply`（D-084，
                确认事项 145；与控制器判断是否自动重建时读取的是同一取值）。没有待生效变更时也给出，客户端在发起 `:upgrade` 之前据此提示：
                `on_rebuild` 时变更记在实例上、沙箱继续运行原镜像，要等 `:rebuild`（所有者可以发起）才实际运行，`:upgrade` 对运行中
                实例的重启不会换镜像；`auto_rebuild` 时运行中实例的 `:upgrade` 直接改为受保护的重建（操作类型 `rebuild`），停止或休眠
                的实例在下一次启动、唤醒或重启时重建（不能安全重建时照常启动，见 `sandbox_upgrade_rebuild_skipped`）。
                 Example: on_rebuild.
            upgrade_pending (Union[Unset, InstanceSandboxUpgrade]): 沙箱仍运行原来的 Runtime 版本或镜像（D-084，确认事项 145）：实例的
                `runtime_version_id` / 镜像（或待生效的变更）在
                沙箱重新创建后才实际运行。`apply` 是租户策略 `sandbox_upgrade_apply`：`on_rebuild` 时需要 `:rebuild`，`auto_rebuild`
                时下一次启动、唤醒或重启会自动改为受保护的重建。
     """

    wake: InstanceSandboxWake
    upgrade_apply: SandboxUpgradeApply
    upgrade_pending: Union[Unset, 'InstanceSandboxUpgrade'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_sandbox_upgrade import InstanceSandboxUpgrade
        wake = self.wake.value

        upgrade_apply = self.upgrade_apply.value

        upgrade_pending: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.upgrade_pending, Unset):
            upgrade_pending = self.upgrade_pending.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "wake": wake,
            "upgrade_apply": upgrade_apply,
        })
        if upgrade_pending is not UNSET:
            field_dict["upgrade_pending"] = upgrade_pending

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_sandbox_upgrade import InstanceSandboxUpgrade
        d = dict(src_dict)
        wake = InstanceSandboxWake(d.pop("wake"))




        upgrade_apply = SandboxUpgradeApply(d.pop("upgrade_apply"))




        _upgrade_pending = d.pop("upgrade_pending", UNSET)
        upgrade_pending: Union[Unset, InstanceSandboxUpgrade]
        if isinstance(_upgrade_pending,  Unset):
            upgrade_pending = UNSET
        else:
            upgrade_pending = InstanceSandboxUpgrade.from_dict(_upgrade_pending)




        instance_sandbox = cls(
            wake=wake,
            upgrade_apply=upgrade_apply,
            upgrade_pending=upgrade_pending,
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
