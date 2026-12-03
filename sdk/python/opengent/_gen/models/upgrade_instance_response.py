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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.instance import Instance
  from ..models.operation import Operation





T = TypeVar("T", bound="UpgradeInstanceResponse")



@_attrs_define
class UpgradeInstanceResponse:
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
            operation (Union[Unset, Operation]):
            waiting_image (Union[Unset, bool]): 镜像在目标版本上的构建尚未就绪，变更已记为待生效（租户策略 `upgrade_when_image_not_ready=wait`）
     """

    instance: 'Instance'
    operation: Union[Unset, 'Operation'] = UNSET
    waiting_image: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance import Instance
        from ..models.operation import Operation
        instance = self.instance.to_dict()

        operation: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.operation, Unset):
            operation = self.operation.to_dict()

        waiting_image = self.waiting_image


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "instance": instance,
        })
        if operation is not UNSET:
            field_dict["operation"] = operation
        if waiting_image is not UNSET:
            field_dict["waiting_image"] = waiting_image

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance import Instance
        from ..models.operation import Operation
        d = dict(src_dict)
        instance = Instance.from_dict(d.pop("instance"))




        _operation = d.pop("operation", UNSET)
        operation: Union[Unset, Operation]
        if isinstance(_operation,  Unset):
            operation = UNSET
        else:
            operation = Operation.from_dict(_operation)




        waiting_image = d.pop("waiting_image", UNSET)

        upgrade_instance_response = cls(
            instance=instance,
            operation=operation,
            waiting_image=waiting_image,
        )


        upgrade_instance_response.additional_properties = d
        return upgrade_instance_response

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
