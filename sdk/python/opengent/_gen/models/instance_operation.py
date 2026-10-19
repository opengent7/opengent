from collections.abc import Mapping
from typing import (
  TYPE_CHECKING,
  Any,
  BinaryIO,
  Generator,
  Optional,
  TextIO,
  TypeVar,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.instance import Instance
  from ..models.operation import Operation





T = TypeVar("T", bound="InstanceOperation")



@_attrs_define
class InstanceOperation:
    """ 
        Attributes:
            instance (Instance):
            operation (Operation):
     """

    instance: 'Instance'
    operation: 'Operation'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance import Instance
        from ..models.operation import Operation
        instance = self.instance.to_dict()

        operation = self.operation.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "instance": instance,
            "operation": operation,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance import Instance
        from ..models.operation import Operation
        d = dict(src_dict)
        instance = Instance.from_dict(d.pop("instance"))




        operation = Operation.from_dict(d.pop("operation"))




        instance_operation = cls(
            instance=instance,
            operation=operation,
        )


        instance_operation.additional_properties = d
        return instance_operation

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
