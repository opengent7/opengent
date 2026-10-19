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
from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxDriver")



@_attrs_define
class SandboxDriver:
    """ 
        Attributes:
            driver (SandboxDriverDriver):
            hosting (list[SandboxDriverHostingItem]): 该驱动支持、且当前租户可以使用的托管方式（套餐未开放时不含 saas）
     """

    driver: SandboxDriverDriver
    hosting: list[SandboxDriverHostingItem]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        driver = self.driver.value

        hosting = []
        for hosting_item_data in self.hosting:
            hosting_item = hosting_item_data.value
            hosting.append(hosting_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "driver": driver,
            "hosting": hosting,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        driver = SandboxDriverDriver(d.pop("driver"))




        hosting = []
        _hosting = d.pop("hosting")
        for hosting_item_data in (_hosting):
            hosting_item = SandboxDriverHostingItem(hosting_item_data)



            hosting.append(hosting_item)


        sandbox_driver = cls(
            driver=driver,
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
