from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.runtime_verification_check_status import RuntimeVerificationCheckStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="RuntimeVerificationCheck")



@_attrs_define
class RuntimeVerificationCheck:
    """ 
        Attributes:
            name (str):
            status (RuntimeVerificationCheckStatus):
            detail (str):
     """

    name: str
    status: RuntimeVerificationCheckStatus
    detail: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        status = self.status.value

        detail = self.detail


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "status": status,
            "detail": detail,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        status = RuntimeVerificationCheckStatus(d.pop("status"))




        detail = d.pop("detail")

        runtime_verification_check = cls(
            name=name,
            status=status,
            detail=detail,
        )


        runtime_verification_check.additional_properties = d
        return runtime_verification_check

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
