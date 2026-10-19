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

from ..models.system_settings_update_default_locale import (
  SystemSettingsUpdateDefaultLocale,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.branding import Branding





T = TypeVar("T", bound="SystemSettingsUpdate")



@_attrs_define
class SystemSettingsUpdate:
    """ 
        Attributes:
            branding (Branding):
            default_locale (SystemSettingsUpdateDefaultLocale):
            default_timezone (str):
     """

    branding: 'Branding'
    default_locale: SystemSettingsUpdateDefaultLocale
    default_timezone: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.branding import Branding
        branding = self.branding.to_dict()

        default_locale = self.default_locale.value

        default_timezone = self.default_timezone


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "branding": branding,
            "default_locale": default_locale,
            "default_timezone": default_timezone,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.branding import Branding
        d = dict(src_dict)
        branding = Branding.from_dict(d.pop("branding"))




        default_locale = SystemSettingsUpdateDefaultLocale(d.pop("default_locale"))




        default_timezone = d.pop("default_timezone")

        system_settings_update = cls(
            branding=branding,
            default_locale=default_locale,
            default_timezone=default_timezone,
        )


        system_settings_update.additional_properties = d
        return system_settings_update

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
