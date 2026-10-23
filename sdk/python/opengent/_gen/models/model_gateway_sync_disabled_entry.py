from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewaySyncDisabledEntry")



@_attrs_define
class ModelGatewaySyncDisabledEntry:
    """ 
        Attributes:
            id (str):
            backend_model (str):
            model_slug (str):
     """

    id: str
    backend_model: str
    model_slug: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        backend_model = self.backend_model

        model_slug = self.model_slug


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "backend_model": backend_model,
            "model_slug": model_slug,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        backend_model = d.pop("backend_model")

        model_slug = d.pop("model_slug")

        model_gateway_sync_disabled_entry = cls(
            id=id,
            backend_model=backend_model,
            model_slug=model_slug,
        )


        model_gateway_sync_disabled_entry.additional_properties = d
        return model_gateway_sync_disabled_entry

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
