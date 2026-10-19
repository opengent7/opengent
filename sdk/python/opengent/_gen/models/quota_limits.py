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

from ..types import UNSET, Unset

T = TypeVar("T", bound="QuotaLimits")



@_attrs_define
class QuotaLimits:
    """ 一级配额；省略的项不限制（在成员配额中表示沿用默认值）

        Attributes:
            instances (Union[Unset, int]):
            running_instances (Union[Unset, int]):
            cpu_cores (Union[Unset, int]):
            memory_gib (Union[Unset, int]):
            storage_gib (Union[Unset, int]):
     """

    instances: Union[Unset, int] = UNSET
    running_instances: Union[Unset, int] = UNSET
    cpu_cores: Union[Unset, int] = UNSET
    memory_gib: Union[Unset, int] = UNSET
    storage_gib: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        instances = self.instances

        running_instances = self.running_instances

        cpu_cores = self.cpu_cores

        memory_gib = self.memory_gib

        storage_gib = self.storage_gib


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if instances is not UNSET:
            field_dict["instances"] = instances
        if running_instances is not UNSET:
            field_dict["running_instances"] = running_instances
        if cpu_cores is not UNSET:
            field_dict["cpu_cores"] = cpu_cores
        if memory_gib is not UNSET:
            field_dict["memory_gib"] = memory_gib
        if storage_gib is not UNSET:
            field_dict["storage_gib"] = storage_gib

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        instances = d.pop("instances", UNSET)

        running_instances = d.pop("running_instances", UNSET)

        cpu_cores = d.pop("cpu_cores", UNSET)

        memory_gib = d.pop("memory_gib", UNSET)

        storage_gib = d.pop("storage_gib", UNSET)

        quota_limits = cls(
            instances=instances,
            running_instances=running_instances,
            cpu_cores=cpu_cores,
            memory_gib=memory_gib,
            storage_gib=storage_gib,
        )


        quota_limits.additional_properties = d
        return quota_limits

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
