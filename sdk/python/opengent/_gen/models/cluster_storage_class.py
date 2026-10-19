from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ClusterStorageClass")



@_attrs_define
class ClusterStorageClass:
    """ 
        Attributes:
            name (str):
            provisioner (str):
            is_default (bool):
            allow_expansion (bool):
     """

    name: str
    provisioner: str
    is_default: bool
    allow_expansion: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        provisioner = self.provisioner

        is_default = self.is_default

        allow_expansion = self.allow_expansion


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "provisioner": provisioner,
            "is_default": is_default,
            "allow_expansion": allow_expansion,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        provisioner = d.pop("provisioner")

        is_default = d.pop("is_default")

        allow_expansion = d.pop("allow_expansion")

        cluster_storage_class = cls(
            name=name,
            provisioner=provisioner,
            is_default=is_default,
            allow_expansion=allow_expansion,
        )


        cluster_storage_class.additional_properties = d
        return cluster_storage_class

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
