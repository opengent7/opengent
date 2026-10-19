import datetime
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
from dateutil.parser import isoparse

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.user_preferences import UserPreferences





T = TypeVar("T", bound="User")



@_attrs_define
class User:
    """ 
        Attributes:
            id (str):
            email (str):
            name (str):
            is_super_admin (bool):
            must_change_password (bool):
            locale (Union[Unset, str]):
            timezone (Union[Unset, str]):
            preferences (Union[Unset, UserPreferences]):
            preferences_updated_at (Union[Unset, datetime.datetime]): 最后一次修改偏好的时间；从未修改时缺省
     """

    id: str
    email: str
    name: str
    is_super_admin: bool
    must_change_password: bool
    locale: Union[Unset, str] = UNSET
    timezone: Union[Unset, str] = UNSET
    preferences: Union[Unset, 'UserPreferences'] = UNSET
    preferences_updated_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.user_preferences import UserPreferences
        id = self.id

        email = self.email

        name = self.name

        is_super_admin = self.is_super_admin

        must_change_password = self.must_change_password

        locale = self.locale

        timezone = self.timezone

        preferences: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.preferences, Unset):
            preferences = self.preferences.to_dict()

        preferences_updated_at: Union[Unset, str] = UNSET
        if not isinstance(self.preferences_updated_at, Unset):
            preferences_updated_at = self.preferences_updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "email": email,
            "name": name,
            "is_super_admin": is_super_admin,
            "must_change_password": must_change_password,
        })
        if locale is not UNSET:
            field_dict["locale"] = locale
        if timezone is not UNSET:
            field_dict["timezone"] = timezone
        if preferences is not UNSET:
            field_dict["preferences"] = preferences
        if preferences_updated_at is not UNSET:
            field_dict["preferences_updated_at"] = preferences_updated_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.user_preferences import UserPreferences
        d = dict(src_dict)
        id = d.pop("id")

        email = d.pop("email")

        name = d.pop("name")

        is_super_admin = d.pop("is_super_admin")

        must_change_password = d.pop("must_change_password")

        locale = d.pop("locale", UNSET)

        timezone = d.pop("timezone", UNSET)

        _preferences = d.pop("preferences", UNSET)
        preferences: Union[Unset, UserPreferences]
        if isinstance(_preferences,  Unset):
            preferences = UNSET
        else:
            preferences = UserPreferences.from_dict(_preferences)




        _preferences_updated_at = d.pop("preferences_updated_at", UNSET)
        preferences_updated_at: Union[Unset, datetime.datetime]
        if isinstance(_preferences_updated_at,  Unset):
            preferences_updated_at = UNSET
        else:
            preferences_updated_at = isoparse(_preferences_updated_at)




        user = cls(
            id=id,
            email=email,
            name=name,
            is_super_admin=is_super_admin,
            must_change_password=must_change_password,
            locale=locale,
            timezone=timezone,
            preferences=preferences,
            preferences_updated_at=preferences_updated_at,
        )


        user.additional_properties = d
        return user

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
