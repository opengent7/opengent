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

from ..models.update_me_request_locale import UpdateMeRequestLocale
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.user_preferences import UserPreferences





T = TypeVar("T", bound="UpdateMeRequest")



@_attrs_define
class UpdateMeRequest:
    """ 
        Attributes:
            name (Union[Unset, str]):
            locale (Union[Unset, UpdateMeRequestLocale]):
            timezone (Union[Unset, str]):
            preferences (Union[Unset, UserPreferences]):
     """

    name: Union[Unset, str] = UNSET
    locale: Union[Unset, UpdateMeRequestLocale] = UNSET
    timezone: Union[Unset, str] = UNSET
    preferences: Union[Unset, 'UserPreferences'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.user_preferences import UserPreferences
        name = self.name

        locale: Union[Unset, str] = UNSET
        if not isinstance(self.locale, Unset):
            locale = self.locale.value


        timezone = self.timezone

        preferences: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.preferences, Unset):
            preferences = self.preferences.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if locale is not UNSET:
            field_dict["locale"] = locale
        if timezone is not UNSET:
            field_dict["timezone"] = timezone
        if preferences is not UNSET:
            field_dict["preferences"] = preferences

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.user_preferences import UserPreferences
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        _locale = d.pop("locale", UNSET)
        locale: Union[Unset, UpdateMeRequestLocale]
        if isinstance(_locale,  Unset):
            locale = UNSET
        else:
            locale = UpdateMeRequestLocale(_locale)




        timezone = d.pop("timezone", UNSET)

        _preferences = d.pop("preferences", UNSET)
        preferences: Union[Unset, UserPreferences]
        if isinstance(_preferences,  Unset):
            preferences = UNSET
        else:
            preferences = UserPreferences.from_dict(_preferences)




        update_me_request = cls(
            name=name,
            locale=locale,
            timezone=timezone,
            preferences=preferences,
        )


        update_me_request.additional_properties = d
        return update_me_request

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
