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

T = TypeVar("T", bound="CreateBreakGlassGrantRequest")



@_attrs_define
class CreateBreakGlassGrantRequest:
    """ 
        Attributes:
            reason (str):
            duration_minutes (Union[Unset, int]): 默认 60
            include_filesystem (Union[Unset, bool]): 是否允许只读查看文件（`filesystem:read`），默认 false
     """

    reason: str
    duration_minutes: Union[Unset, int] = UNSET
    include_filesystem: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        reason = self.reason

        duration_minutes = self.duration_minutes

        include_filesystem = self.include_filesystem


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "reason": reason,
        })
        if duration_minutes is not UNSET:
            field_dict["duration_minutes"] = duration_minutes
        if include_filesystem is not UNSET:
            field_dict["include_filesystem"] = include_filesystem

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        reason = d.pop("reason")

        duration_minutes = d.pop("duration_minutes", UNSET)

        include_filesystem = d.pop("include_filesystem", UNSET)

        create_break_glass_grant_request = cls(
            reason=reason,
            duration_minutes=duration_minutes,
            include_filesystem=include_filesystem,
        )


        create_break_glass_grant_request.additional_properties = d
        return create_break_glass_grant_request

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
