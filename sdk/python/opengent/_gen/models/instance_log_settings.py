from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceLogSettings")



@_attrs_define
class InstanceLogSettings:
    """ 
        Attributes:
            redact_secrets (bool): 返回实例日志前替换格式已知的 Key 与令牌（第 228 项），默认 false：日志按 R12 原样返回（Runtime 本身不写会话内容与密钥）。
                开启后是尽力而为的额外一层，只能挡住格式已知的密钥。
     """

    redact_secrets: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        redact_secrets = self.redact_secrets


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "redact_secrets": redact_secrets,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        redact_secrets = d.pop("redact_secrets")

        instance_log_settings = cls(
            redact_secrets=redact_secrets,
        )


        instance_log_settings.additional_properties = d
        return instance_log_settings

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
