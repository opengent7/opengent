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

from ..models.instance_class_input_allowed_target_types_item import (
    InstanceClassInputAllowedTargetTypesItem,
)
from ..models.instance_class_input_sandbox_level import InstanceClassInputSandboxLevel
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceClassInput")



@_attrs_define
class InstanceClassInput:
    """ 
        Attributes:
            key (str): 小写字母、数字与连字符，租户内唯一；修改时忽略
            name (str):
            cpu_millis (int):
            memory_bytes (int): 512 MiB – 256 GiB
            disk_bytes (int): 1 GiB – 2 TiB
            sandbox_level (Union[Unset, InstanceClassInputSandboxLevel]): 省略时为 `standard`。
            allowed_target_types (Union[Unset, list[InstanceClassInputAllowedTargetTypesItem]]):
            allow_member_ssh_targets (Union[Unset, bool]): 允许本规格的实例放到所有者自托管的 SSH 机器上（租户开关 `allow_member_ssh_targets`
                也要开启），不受 `allowed_target_types`
                限制；成员机器只提供标准隔离，`sandbox_level` 不是 `standard` 时开启返回 `INVALID_ARGUMENT`。省略时为 false（修改时同样按 false 处理）。
            allowed_project_ids (Union[Unset, list[str]]):
            default (Union[Unset, bool]): 省略时为 `false`。
     """

    key: str
    name: str
    cpu_millis: int
    memory_bytes: int
    disk_bytes: int
    sandbox_level: Union[Unset, InstanceClassInputSandboxLevel] = UNSET
    allowed_target_types: Union[Unset, list[InstanceClassInputAllowedTargetTypesItem]] = UNSET
    allow_member_ssh_targets: Union[Unset, bool] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    default: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        key = self.key

        name = self.name

        cpu_millis = self.cpu_millis

        memory_bytes = self.memory_bytes

        disk_bytes = self.disk_bytes

        sandbox_level: Union[Unset, str] = UNSET
        if not isinstance(self.sandbox_level, Unset):
            sandbox_level = self.sandbox_level.value


        allowed_target_types: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_target_types, Unset):
            allowed_target_types = []
            for allowed_target_types_item_data in self.allowed_target_types:
                allowed_target_types_item = allowed_target_types_item_data.value
                allowed_target_types.append(allowed_target_types_item)



        allow_member_ssh_targets = self.allow_member_ssh_targets

        allowed_project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_project_ids, Unset):
            allowed_project_ids = self.allowed_project_ids



        default = self.default


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "key": key,
            "name": name,
            "cpu_millis": cpu_millis,
            "memory_bytes": memory_bytes,
            "disk_bytes": disk_bytes,
        })
        if sandbox_level is not UNSET:
            field_dict["sandbox_level"] = sandbox_level
        if allowed_target_types is not UNSET:
            field_dict["allowed_target_types"] = allowed_target_types
        if allow_member_ssh_targets is not UNSET:
            field_dict["allow_member_ssh_targets"] = allow_member_ssh_targets
        if allowed_project_ids is not UNSET:
            field_dict["allowed_project_ids"] = allowed_project_ids
        if default is not UNSET:
            field_dict["default"] = default

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        key = d.pop("key")

        name = d.pop("name")

        cpu_millis = d.pop("cpu_millis")

        memory_bytes = d.pop("memory_bytes")

        disk_bytes = d.pop("disk_bytes")

        _sandbox_level = d.pop("sandbox_level", UNSET)
        sandbox_level: Union[Unset, InstanceClassInputSandboxLevel]
        if isinstance(_sandbox_level,  Unset):
            sandbox_level = UNSET
        else:
            sandbox_level = InstanceClassInputSandboxLevel(_sandbox_level)




        allowed_target_types = []
        _allowed_target_types = d.pop("allowed_target_types", UNSET)
        for allowed_target_types_item_data in (_allowed_target_types or []):
            allowed_target_types_item = InstanceClassInputAllowedTargetTypesItem(allowed_target_types_item_data)



            allowed_target_types.append(allowed_target_types_item)


        allow_member_ssh_targets = d.pop("allow_member_ssh_targets", UNSET)

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        default = d.pop("default", UNSET)

        instance_class_input = cls(
            key=key,
            name=name,
            cpu_millis=cpu_millis,
            memory_bytes=memory_bytes,
            disk_bytes=disk_bytes,
            sandbox_level=sandbox_level,
            allowed_target_types=allowed_target_types,
            allow_member_ssh_targets=allow_member_ssh_targets,
            allowed_project_ids=allowed_project_ids,
            default=default,
        )


        instance_class_input.additional_properties = d
        return instance_class_input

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
