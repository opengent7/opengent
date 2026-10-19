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

T = TypeVar("T", bound="RebuildInstanceRequest")



@_attrs_define
class RebuildInstanceRequest:
    """ 
        Attributes:
            snapshot_id (Union[Unset, str]): 恢复的快照（必须属于该实例且可用）；省略时使用重建前快照，跳过重建前快照时使用最近一份可用快照
            target_id (Union[Unset, str]): 重建到的执行目标（所属项目可用、实例规格允许）；省略时保持原目标
            skip_snapshot (Union[Unset, bool]): 不创建重建前快照 Default: False.
     """

    snapshot_id: Union[Unset, str] = UNSET
    target_id: Union[Unset, str] = UNSET
    skip_snapshot: Union[Unset, bool] = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        snapshot_id = self.snapshot_id

        target_id = self.target_id

        skip_snapshot = self.skip_snapshot


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if snapshot_id is not UNSET:
            field_dict["snapshot_id"] = snapshot_id
        if target_id is not UNSET:
            field_dict["target_id"] = target_id
        if skip_snapshot is not UNSET:
            field_dict["skip_snapshot"] = skip_snapshot

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        snapshot_id = d.pop("snapshot_id", UNSET)

        target_id = d.pop("target_id", UNSET)

        skip_snapshot = d.pop("skip_snapshot", UNSET)

        rebuild_instance_request = cls(
            snapshot_id=snapshot_id,
            target_id=target_id,
            skip_snapshot=skip_snapshot,
        )


        rebuild_instance_request.additional_properties = d
        return rebuild_instance_request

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
