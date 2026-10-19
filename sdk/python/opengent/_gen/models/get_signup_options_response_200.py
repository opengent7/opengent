from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.get_signup_options_response_200_mode import (
    GetSignupOptionsResponse200Mode,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="GetSignupOptionsResponse200")



@_attrs_define
class GetSignupOptionsResponse200:
    """ 
        Attributes:
            mode (GetSignupOptionsResponse200Mode):
     """

    mode: GetSignupOptionsResponse200Mode
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        mode = self.mode.value


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "mode": mode,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        mode = GetSignupOptionsResponse200Mode(d.pop("mode"))




        get_signup_options_response_200 = cls(
            mode=mode,
        )


        get_signup_options_response_200.additional_properties = d
        return get_signup_options_response_200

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
