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

T = TypeVar("T", bound="SecretEnvSettings")



@_attrs_define
class SecretEnvSettings:
    """ 
        Attributes:
            bindable_t3code_env_names (list[str]): 已放行、env 密钥可以使用的 `T3CODE_` 变量名（默认空）
            candidates (list[str]): 可以放行的 `T3CODE_` 变量名（平台评估过的固定列表）
     """

    bindable_t3code_env_names: list[str]
    candidates: list[str]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        bindable_t3code_env_names = self.bindable_t3code_env_names



        candidates = self.candidates




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "bindable_t3code_env_names": bindable_t3code_env_names,
            "candidates": candidates,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        bindable_t3code_env_names = cast(list[str], d.pop("bindable_t3code_env_names"))


        candidates = cast(list[str], d.pop("candidates"))


        secret_env_settings = cls(
            bindable_t3code_env_names=bindable_t3code_env_names,
            candidates=candidates,
        )


        secret_env_settings.additional_properties = d
        return secret_env_settings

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
