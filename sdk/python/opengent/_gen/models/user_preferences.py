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

from ..models.user_preferences_color_theme import UserPreferencesColorTheme
from ..models.user_preferences_theme import UserPreferencesTheme
from ..types import UNSET, Unset

T = TypeVar("T", bound="UserPreferences")



@_attrs_define
class UserPreferences:
    """ 
        Attributes:
            theme (Union[Unset, UserPreferencesTheme]): 明暗模式；缺省表示跟随系统
            color_theme (Union[Unset, UserPreferencesColorTheme]): 色彩主题；缺省为 zinc
     """

    theme: Union[Unset, UserPreferencesTheme] = UNSET
    color_theme: Union[Unset, UserPreferencesColorTheme] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        theme: Union[Unset, str] = UNSET
        if not isinstance(self.theme, Unset):
            theme = self.theme.value


        color_theme: Union[Unset, str] = UNSET
        if not isinstance(self.color_theme, Unset):
            color_theme = self.color_theme.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if theme is not UNSET:
            field_dict["theme"] = theme
        if color_theme is not UNSET:
            field_dict["color_theme"] = color_theme

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        _theme = d.pop("theme", UNSET)
        theme: Union[Unset, UserPreferencesTheme]
        if isinstance(_theme,  Unset):
            theme = UNSET
        else:
            theme = UserPreferencesTheme(_theme)




        _color_theme = d.pop("color_theme", UNSET)
        color_theme: Union[Unset, UserPreferencesColorTheme]
        if isinstance(_color_theme,  Unset):
            color_theme = UNSET
        else:
            color_theme = UserPreferencesColorTheme(_color_theme)




        user_preferences = cls(
            theme=theme,
            color_theme=color_theme,
        )


        user_preferences.additional_properties = d
        return user_preferences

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
