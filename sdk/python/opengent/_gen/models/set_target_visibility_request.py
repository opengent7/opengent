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

from ..models.set_target_visibility_request_mode import SetTargetVisibilityRequestMode
from ..types import UNSET, Unset

T = TypeVar("T", bound="SetTargetVisibilityRequest")



@_attrs_define
class SetTargetVisibilityRequest:
    """ 
        Attributes:
            mode (SetTargetVisibilityRequestMode):
            project_ids (Union[Unset, list[str]]):
     """

    mode: SetTargetVisibilityRequestMode
    project_ids: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        mode = self.mode.value

        project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.project_ids, Unset):
            project_ids = self.project_ids




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "mode": mode,
        })
        if project_ids is not UNSET:
            field_dict["project_ids"] = project_ids

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        mode = SetTargetVisibilityRequestMode(d.pop("mode"))




        project_ids = cast(list[str], d.pop("project_ids", UNSET))


        set_target_visibility_request = cls(
            mode=mode,
            project_ids=project_ids,
        )


        set_target_visibility_request.additional_properties = d
        return set_target_visibility_request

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
