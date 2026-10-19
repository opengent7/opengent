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

from ..models.capability_type import CapabilityType
from ..models.set_capability_assignment_request_mode import (
    SetCapabilityAssignmentRequestMode,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="SetCapabilityAssignmentRequest")



@_attrs_define
class SetCapabilityAssignmentRequest:
    """ 
        Attributes:
            capability_type (CapabilityType):
            capability_id (str):
            mode (SetCapabilityAssignmentRequestMode):
            project_id (Union[Unset, str]):
     """

    capability_type: CapabilityType
    capability_id: str
    mode: SetCapabilityAssignmentRequestMode
    project_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        capability_type = self.capability_type.value

        capability_id = self.capability_id

        mode = self.mode.value

        project_id = self.project_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "capability_type": capability_type,
            "capability_id": capability_id,
            "mode": mode,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        capability_type = CapabilityType(d.pop("capability_type"))




        capability_id = d.pop("capability_id")

        mode = SetCapabilityAssignmentRequestMode(d.pop("mode"))




        project_id = d.pop("project_id", UNSET)

        set_capability_assignment_request = cls(
            capability_type=capability_type,
            capability_id=capability_id,
            mode=mode,
            project_id=project_id,
        )


        set_capability_assignment_request.additional_properties = d
        return set_capability_assignment_request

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
