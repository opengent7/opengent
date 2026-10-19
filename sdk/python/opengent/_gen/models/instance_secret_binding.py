from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.instance_secret_binding_scope import InstanceSecretBindingScope
from ..models.instance_secret_binding_type import InstanceSecretBindingType
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceSecretBinding")



@_attrs_define
class InstanceSecretBinding:
    """ 
        Attributes:
            secret_id (str):
            name (str):
            scope (InstanceSecretBindingScope):
            type_ (InstanceSecretBindingType):
            usable (bool):
     """

    secret_id: str
    name: str
    scope: InstanceSecretBindingScope
    type_: InstanceSecretBindingType
    usable: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        secret_id = self.secret_id

        name = self.name

        scope = self.scope.value

        type_ = self.type_.value

        usable = self.usable


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "secret_id": secret_id,
            "name": name,
            "scope": scope,
            "type": type_,
            "usable": usable,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        secret_id = d.pop("secret_id")

        name = d.pop("name")

        scope = InstanceSecretBindingScope(d.pop("scope"))




        type_ = InstanceSecretBindingType(d.pop("type"))




        usable = d.pop("usable")

        instance_secret_binding = cls(
            secret_id=secret_id,
            name=name,
            scope=scope,
            type_=type_,
            usable=usable,
        )


        instance_secret_binding.additional_properties = d
        return instance_secret_binding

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
