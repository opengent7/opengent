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

T = TypeVar("T", bound="Branding")



@_attrs_define
class Branding:
    """ 
        Attributes:
            display_name (Union[Unset, str]): 产品显示名
            primary_color (Union[Unset, str]): 主色
            logo_light_asset_id (Union[Unset, str]): 浅色背景使用的 Logo
            logo_dark_asset_id (Union[Unset, str]): 深色背景使用的 Logo
     """

    display_name: Union[Unset, str] = UNSET
    primary_color: Union[Unset, str] = UNSET
    logo_light_asset_id: Union[Unset, str] = UNSET
    logo_dark_asset_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        display_name = self.display_name

        primary_color = self.primary_color

        logo_light_asset_id = self.logo_light_asset_id

        logo_dark_asset_id = self.logo_dark_asset_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if display_name is not UNSET:
            field_dict["display_name"] = display_name
        if primary_color is not UNSET:
            field_dict["primary_color"] = primary_color
        if logo_light_asset_id is not UNSET:
            field_dict["logo_light_asset_id"] = logo_light_asset_id
        if logo_dark_asset_id is not UNSET:
            field_dict["logo_dark_asset_id"] = logo_dark_asset_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        display_name = d.pop("display_name", UNSET)

        primary_color = d.pop("primary_color", UNSET)

        logo_light_asset_id = d.pop("logo_light_asset_id", UNSET)

        logo_dark_asset_id = d.pop("logo_dark_asset_id", UNSET)

        branding = cls(
            display_name=display_name,
            primary_color=primary_color,
            logo_light_asset_id=logo_light_asset_id,
            logo_dark_asset_id=logo_dark_asset_id,
        )


        branding.additional_properties = d
        return branding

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
