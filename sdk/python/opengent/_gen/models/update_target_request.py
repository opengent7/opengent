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

from ..models.update_target_request_min_sandbox_level import (
  UpdateTargetRequestMinSandboxLevel,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.update_target_request_labels import UpdateTargetRequestLabels





T = TypeVar("T", bound="UpdateTargetRequest")



@_attrs_define
class UpdateTargetRequest:
    """ 
        Attributes:
            name (Union[Unset, str]):
            min_sandbox_level (Union[Unset, UpdateTargetRequestMinSandboxLevel]):
            labels (Union[Unset, UpdateTargetRequestLabels]):
     """

    name: Union[Unset, str] = UNSET
    min_sandbox_level: Union[Unset, UpdateTargetRequestMinSandboxLevel] = UNSET
    labels: Union[Unset, 'UpdateTargetRequestLabels'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.update_target_request_labels import UpdateTargetRequestLabels
        name = self.name

        min_sandbox_level: Union[Unset, str] = UNSET
        if not isinstance(self.min_sandbox_level, Unset):
            min_sandbox_level = self.min_sandbox_level.value


        labels: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if min_sandbox_level is not UNSET:
            field_dict["min_sandbox_level"] = min_sandbox_level
        if labels is not UNSET:
            field_dict["labels"] = labels

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.update_target_request_labels import UpdateTargetRequestLabels
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        _min_sandbox_level = d.pop("min_sandbox_level", UNSET)
        min_sandbox_level: Union[Unset, UpdateTargetRequestMinSandboxLevel]
        if isinstance(_min_sandbox_level,  Unset):
            min_sandbox_level = UNSET
        else:
            min_sandbox_level = UpdateTargetRequestMinSandboxLevel(_min_sandbox_level)




        _labels = d.pop("labels", UNSET)
        labels: Union[Unset, UpdateTargetRequestLabels]
        if isinstance(_labels,  Unset):
            labels = UNSET
        else:
            labels = UpdateTargetRequestLabels.from_dict(_labels)




        update_target_request = cls(
            name=name,
            min_sandbox_level=min_sandbox_level,
            labels=labels,
        )


        update_target_request.additional_properties = d
        return update_target_request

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
