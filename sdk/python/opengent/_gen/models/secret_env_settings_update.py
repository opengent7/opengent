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

from ..types import UNSET, Unset

T = TypeVar("T", bound="SecretEnvSettingsUpdate")



@_attrs_define
class SecretEnvSettingsUpdate:
    """ 
        Attributes:
            bindable_t3code_env_names (list[str]): 放行的 `T3CODE_` 变量名，只能取 `candidates` 中的值
     """

    bindable_t3code_env_names: list[str]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        bindable_t3code_env_names = self.bindable_t3code_env_names




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "bindable_t3code_env_names": bindable_t3code_env_names,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        bindable_t3code_env_names = cast(list[str], d.pop("bindable_t3code_env_names"))


        secret_env_settings_update = cls(
            bindable_t3code_env_names=bindable_t3code_env_names,
        )


        secret_env_settings_update.additional_properties = d
        return secret_env_settings_update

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
