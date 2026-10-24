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
            runtime_version_id (Union[Unset, str]): 仅用于继续已有受保护来源的未完成恢复，显式选择已发布的 Runtime 版本（rtv_ ID）；省略时保持原版本。可用于旧 Runtime
                不支持安全恢复时升级恢复环境，原恢复快照和备份保护保持不变；显式选择时清除先前待生效的 Runtime 升级，避免恢复版本被覆盖。 Example: rtv_01j9z3k6x8q2w5e7r9t1y3u5i7.
            snapshot_id (Union[Unset, str]):
                恢复的快照（必须属于该实例且可用）；省略时使用重建前快照。恢复失败后重试沿用受保护的原恢复来源，不能改用部分恢复的数据或其他快照。选择历史快照时仍须先备份当前可读取的数据。
            target_id (Union[Unset, str]): 重建到的执行目标（所属项目可用、实例规格允许）；省略时保持原目标
            skip_snapshot (Union[Unset, bool]): 不创建重建前快照；仅用于继续已有受保护来源的恢复，或原实例未放置/不可达而无法读取当前数据的场景。已放置且非 Unavailable
                的普通实例禁止跳过，返回 INVALID_STATE。无法读取原数据时仅能恢复到已有可用快照的时间点。 Default: False.
            confirm_snapshot_fallback (Union[Unset, bool]): 省略时为 false。确认：原为 `failed` 的沙箱做不出重建前快照时，可以从 `snapshot_id`
                或最近一份可用快照恢复到新的一组卷（快照之后的写入
                留在原卷中）。租户策略 `rebuild_snapshot_fallback=require_confirmation` 时必须带上它才会回退，否则操作以
                `SNAPSHOT_FALLBACK_NOT_CONFIRMED` 失败；`auto_restore_latest`（默认）时不需要。仍会先尝试创建重建前快照。
     """

    runtime_version_id: Union[Unset, str] = UNSET
    snapshot_id: Union[Unset, str] = UNSET
    target_id: Union[Unset, str] = UNSET
    skip_snapshot: Union[Unset, bool] = False
    confirm_snapshot_fallback: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        runtime_version_id = self.runtime_version_id

        snapshot_id = self.snapshot_id

        target_id = self.target_id

        skip_snapshot = self.skip_snapshot

        confirm_snapshot_fallback = self.confirm_snapshot_fallback


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if runtime_version_id is not UNSET:
            field_dict["runtime_version_id"] = runtime_version_id
        if snapshot_id is not UNSET:
            field_dict["snapshot_id"] = snapshot_id
        if target_id is not UNSET:
            field_dict["target_id"] = target_id
        if skip_snapshot is not UNSET:
            field_dict["skip_snapshot"] = skip_snapshot
        if confirm_snapshot_fallback is not UNSET:
            field_dict["confirm_snapshot_fallback"] = confirm_snapshot_fallback

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        runtime_version_id = d.pop("runtime_version_id", UNSET)

        snapshot_id = d.pop("snapshot_id", UNSET)

        target_id = d.pop("target_id", UNSET)

        skip_snapshot = d.pop("skip_snapshot", UNSET)

        confirm_snapshot_fallback = d.pop("confirm_snapshot_fallback", UNSET)

        rebuild_instance_request = cls(
            runtime_version_id=runtime_version_id,
            snapshot_id=snapshot_id,
            target_id=target_id,
            skip_snapshot=skip_snapshot,
            confirm_snapshot_fallback=confirm_snapshot_fallback,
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
