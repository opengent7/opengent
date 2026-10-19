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

T = TypeVar("T", bound="CreateServiceAccountKeyRequest")



@_attrs_define
class CreateServiceAccountKeyRequest:
    """ 
        Attributes:
            name (str):
            expires_in_days (int):
            rotate_from (Union[Unset, str]): 被轮换的旧 Key ID；旧 Key 在 `overlap_hours` 后失效
            overlap_hours (Union[Unset, int]): 新旧 Key 并存的小时数（只在轮换时有效），默认 24
     """

    name: str
    expires_in_days: int
    rotate_from: Union[Unset, str] = UNSET
    overlap_hours: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        expires_in_days = self.expires_in_days

        rotate_from = self.rotate_from

        overlap_hours = self.overlap_hours


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "expires_in_days": expires_in_days,
        })
        if rotate_from is not UNSET:
            field_dict["rotate_from"] = rotate_from
        if overlap_hours is not UNSET:
            field_dict["overlap_hours"] = overlap_hours

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        expires_in_days = d.pop("expires_in_days")

        rotate_from = d.pop("rotate_from", UNSET)

        overlap_hours = d.pop("overlap_hours", UNSET)

        create_service_account_key_request = cls(
            name=name,
            expires_in_days=expires_in_days,
            rotate_from=rotate_from,
            overlap_hours=overlap_hours,
        )


        create_service_account_key_request.additional_properties = d
        return create_service_account_key_request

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
