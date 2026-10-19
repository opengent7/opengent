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

from ..models.tenant_update_default_locale import TenantUpdateDefaultLocale
from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantUpdate")



@_attrs_define
class TenantUpdate:
    """ 
        Attributes:
            name (Union[Unset, str]):
            default_locale (Union[Unset, TenantUpdateDefaultLocale]):
            default_timezone (Union[Unset, str]):
     """

    name: Union[Unset, str] = UNSET
    default_locale: Union[Unset, TenantUpdateDefaultLocale] = UNSET
    default_timezone: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        default_locale: Union[Unset, str] = UNSET
        if not isinstance(self.default_locale, Unset):
            default_locale = self.default_locale.value


        default_timezone = self.default_timezone


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if default_locale is not UNSET:
            field_dict["default_locale"] = default_locale
        if default_timezone is not UNSET:
            field_dict["default_timezone"] = default_timezone

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        _default_locale = d.pop("default_locale", UNSET)
        default_locale: Union[Unset, TenantUpdateDefaultLocale]
        if isinstance(_default_locale,  Unset):
            default_locale = UNSET
        else:
            default_locale = TenantUpdateDefaultLocale(_default_locale)




        default_timezone = d.pop("default_timezone", UNSET)

        tenant_update = cls(
            name=name,
            default_locale=default_locale,
            default_timezone=default_timezone,
        )


        tenant_update.additional_properties = d
        return tenant_update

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
