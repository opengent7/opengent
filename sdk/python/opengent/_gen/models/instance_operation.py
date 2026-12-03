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
            instance (Instance):  Example: {'id': 'ins_01j9z3k6x8q2w5e7r9t1y3u5i7', 'revision': 1, 'pinned': False,
                'project_id': 'prj_01j9z3k6x8q2w5e7r9t1y3u5i7', 'owner_id': 'usr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'name': 'my-
                backend-dev', 'state': 'running', 'desired_state': 'running', 'instance_class': 'standard-2c4g', 'resources':
                {'cpu_millis': 2000, 'memory_bytes': 4294967296, 'disk_bytes': 21474836480}, 'target_id':
                'tgt_01j9z3k6x8q2w5e7r9t1y3u5i7', 'node_id': 'nod_01j9z3k6x8q2w5e7r9t1y3u5i7', 'runtime_version_id':
                'rtv_01j9z3k6x8q2w5e7r9t1y3u5i7', 'status_reason': '', 'status_message': '', 'created_at':
                '2026-10-11T08:00:00Z', 'updated_at': '2026-10-11T08:01:00Z', 'environment_id':
                'ea59a095-3a71-56f1-bba3-3f5fb120672c', 'environment_url':
                'https://ins_01j9z3k6x8q2w5e7r9t1y3u5i7.env.example.com', 'environment_id_status': 'confirming',
                'environment_id_pending': True}.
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
