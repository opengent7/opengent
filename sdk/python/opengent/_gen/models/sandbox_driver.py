from collections.abc import Mapping
from typing import (
  TYPE_CHECKING,
  Any,
  BinaryIO,
  Generator,
  Optional,
  TextIO,
  TypeVar,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.sandbox_driver_driver import SandboxDriverDriver
from ..models.sandbox_driver_hosting_item import SandboxDriverHostingItem
from ..models.sandbox_egress_mode import SandboxEgressMode
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_capabilities import SandboxCapabilities
  from ..models.sandbox_resource_limits import SandboxResourceLimits





T = TypeVar("T", bound="SandboxDriver")



@_attrs_define
class SandboxDriver:
    """ 
        Attributes:
            egress_modes (list[SandboxEgressMode]): 驱动支持的出站方式（M7-6）
            driver (SandboxDriverDriver):
            capabilities (SandboxCapabilities): 沙箱目标（或驱动）的能力声明（M7-1，`arch-provider.md`"能力声明"）：驱动默认值按目标配置覆盖托管方式。
                `hibernate=stop` 的目标休眠即停止：唤醒为冷启动，正在运行的进程会重启（界面须标注）。
            limits (SandboxResourceLimits): 单个实例的资源上限（M7-1）：驱动声明与最近一次凭据校验读到的账号上限中逐项较严的一组；0 表示不限。规格超出上限的实例不调度到该目标（失败原因
                `NO_CAPACITY`，消息写明超出的项）
            hosting (list[SandboxDriverHostingItem]): 该驱动支持、且当前租户可以使用的托管方式（套餐未开放时不含 saas）
     """

    egress_modes: list[SandboxEgressMode]
    driver: SandboxDriverDriver
    capabilities: 'SandboxCapabilities'
    limits: 'SandboxResourceLimits'
    hosting: list[SandboxDriverHostingItem]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_capabilities import SandboxCapabilities
        from ..models.sandbox_resource_limits import SandboxResourceLimits
        egress_modes = []
        for egress_modes_item_data in self.egress_modes:
            egress_modes_item = egress_modes_item_data.value
            egress_modes.append(egress_modes_item)



        driver = self.driver.value

        capabilities = self.capabilities.to_dict()

        limits = self.limits.to_dict()

        hosting = []
        for hosting_item_data in self.hosting:
            hosting_item = hosting_item_data.value
            hosting.append(hosting_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "egress_modes": egress_modes,
            "driver": driver,
            "capabilities": capabilities,
            "limits": limits,
            "hosting": hosting,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_capabilities import SandboxCapabilities
        from ..models.sandbox_resource_limits import SandboxResourceLimits
        d = dict(src_dict)
        egress_modes = []
        _egress_modes = d.pop("egress_modes")
        for egress_modes_item_data in (_egress_modes):
            egress_modes_item = SandboxEgressMode(egress_modes_item_data)



            egress_modes.append(egress_modes_item)


        driver = SandboxDriverDriver(d.pop("driver"))




        capabilities = SandboxCapabilities.from_dict(d.pop("capabilities"))




        limits = SandboxResourceLimits.from_dict(d.pop("limits"))




        hosting = []
        _hosting = d.pop("hosting")
        for hosting_item_data in (_hosting):
            hosting_item = SandboxDriverHostingItem(hosting_item_data)



            hosting.append(hosting_item)


        sandbox_driver = cls(
            egress_modes=egress_modes,
            driver=driver,
            capabilities=capabilities,
            limits=limits,
            hosting=hosting,
        )


        sandbox_driver.additional_properties = d
        return sandbox_driver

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
