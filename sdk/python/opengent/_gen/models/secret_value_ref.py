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

T = TypeVar("T", bound="SecretValueRef")



@_attrs_define
class SecretValueRef:
    """ 环境变量或请求头；`secret_id` 与 `value` 二选一（`value` 只用于非敏感值），`prefix` 拼在密钥值前（如 "Bearer "）

        Attributes:
            name (str):
            secret_id (Union[Unset, str]):
            value (Union[Unset, str]):
            prefix (Union[Unset, str]):
     """

    name: str
    secret_id: Union[Unset, str] = UNSET
    value: Union[Unset, str] = UNSET
    prefix: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        secret_id = self.secret_id

        value = self.value

        prefix = self.prefix


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
        })
        if secret_id is not UNSET:
            field_dict["secret_id"] = secret_id
        if value is not UNSET:
            field_dict["value"] = value
        if prefix is not UNSET:
            field_dict["prefix"] = prefix

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        secret_id = d.pop("secret_id", UNSET)

        value = d.pop("value", UNSET)

        prefix = d.pop("prefix", UNSET)

        secret_value_ref = cls(
            name=name,
            secret_id=secret_id,
            value=value,
            prefix=prefix,
        )


        secret_value_ref.additional_properties = d
        return secret_value_ref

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
