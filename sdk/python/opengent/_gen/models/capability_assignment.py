from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.capability_assignment_mode import CapabilityAssignmentMode
from ..models.capability_assignment_scope import CapabilityAssignmentScope
from ..models.capability_type import CapabilityType
from ..types import UNSET, Unset

T = TypeVar("T", bound="CapabilityAssignment")



@_attrs_define
class CapabilityAssignment:
    """ 
        Attributes:
            capability_type (CapabilityType):
            capability_id (str):
            name (str):
            scope (CapabilityAssignmentScope):
            tenant_mode (str): 租户层的下发方式（项目自用条目为空）
            project_mode (str): 项目层的覆盖；空表示继承
            mode (CapabilityAssignmentMode):
     """

    capability_type: CapabilityType
    capability_id: str
    name: str
    scope: CapabilityAssignmentScope
    tenant_mode: str
    project_mode: str
    mode: CapabilityAssignmentMode
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        capability_type = self.capability_type.value

        capability_id = self.capability_id

        name = self.name

        scope = self.scope.value

        tenant_mode = self.tenant_mode

        project_mode = self.project_mode

        mode = self.mode.value


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "capability_type": capability_type,
            "capability_id": capability_id,
            "name": name,
            "scope": scope,
            "tenant_mode": tenant_mode,
            "project_mode": project_mode,
            "mode": mode,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        capability_type = CapabilityType(d.pop("capability_type"))




        capability_id = d.pop("capability_id")

        name = d.pop("name")

        scope = CapabilityAssignmentScope(d.pop("scope"))




        tenant_mode = d.pop("tenant_mode")

        project_mode = d.pop("project_mode")

        mode = CapabilityAssignmentMode(d.pop("mode"))




        capability_assignment = cls(
            capability_type=capability_type,
            capability_id=capability_id,
            name=name,
            scope=scope,
            tenant_mode=tenant_mode,
            project_mode=project_mode,
            mode=mode,
        )


        capability_assignment.additional_properties = d
        return capability_assignment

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
