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

from ..models.update_model_catalog_entry_request_protocols_item import (
    UpdateModelCatalogEntryRequestProtocolsItem,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateModelCatalogEntryRequest")



@_attrs_define
class UpdateModelCatalogEntryRequest:
    """ 
        Attributes:
            model_slug (Union[Unset, str]):
            display_name (Union[Unset, str]):
            protocols (Union[Unset, list[UpdateModelCatalogEntryRequestProtocolsItem]]):
            context_tokens (Union[Unset, int]):
            enabled (Union[Unset, bool]):
     """

    model_slug: Union[Unset, str] = UNSET
    display_name: Union[Unset, str] = UNSET
    protocols: Union[Unset, list[UpdateModelCatalogEntryRequestProtocolsItem]] = UNSET
    context_tokens: Union[Unset, int] = UNSET
    enabled: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        model_slug = self.model_slug

        display_name = self.display_name

        protocols: Union[Unset, list[str]] = UNSET
        if not isinstance(self.protocols, Unset):
            protocols = []
            for protocols_item_data in self.protocols:
                protocols_item = protocols_item_data.value
                protocols.append(protocols_item)



        context_tokens = self.context_tokens

        enabled = self.enabled


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if model_slug is not UNSET:
            field_dict["model_slug"] = model_slug
        if display_name is not UNSET:
            field_dict["display_name"] = display_name
        if protocols is not UNSET:
            field_dict["protocols"] = protocols
        if context_tokens is not UNSET:
            field_dict["context_tokens"] = context_tokens
        if enabled is not UNSET:
            field_dict["enabled"] = enabled

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        model_slug = d.pop("model_slug", UNSET)

        display_name = d.pop("display_name", UNSET)

        protocols = []
        _protocols = d.pop("protocols", UNSET)
        for protocols_item_data in (_protocols or []):
            protocols_item = UpdateModelCatalogEntryRequestProtocolsItem(protocols_item_data)



            protocols.append(protocols_item)


        context_tokens = d.pop("context_tokens", UNSET)

        enabled = d.pop("enabled", UNSET)

        update_model_catalog_entry_request = cls(
            model_slug=model_slug,
            display_name=display_name,
            protocols=protocols,
            context_tokens=context_tokens,
            enabled=enabled,
        )


        update_model_catalog_entry_request.additional_properties = d
        return update_model_catalog_entry_request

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
