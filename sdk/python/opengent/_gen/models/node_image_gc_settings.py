from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="NodeImageGCSettings")



@_attrs_define
class NodeImageGCSettings:
    """ 节点侧镜像回收阈值（第 78 项），经隧道下发到 Docker / SSH 节点，下一轮回收（每小时）生效

        Attributes:
            min_idle_minutes (int): Docker 节点：最近使用后至少保留的分钟数（默认 60）
            max_idle_hours (int): Docker 节点：未使用超过该小时数的租户镜像删除（默认 168）
            max_cache_gib (int): Docker 节点：未使用的租户镜像合计上限（GiB，默认 20；超过时按最近使用时间从旧到新删除）
            rootfs_unreferenced_hours (int): SSH 节点：展平 rootfs 不再被任何实例引用后保留的小时数（默认 24）
     """

    min_idle_minutes: int
    max_idle_hours: int
    max_cache_gib: int
    rootfs_unreferenced_hours: int





    def to_dict(self) -> dict[str, Any]:
        min_idle_minutes = self.min_idle_minutes

        max_idle_hours = self.max_idle_hours

        max_cache_gib = self.max_cache_gib

        rootfs_unreferenced_hours = self.rootfs_unreferenced_hours


        field_dict: dict[str, Any] = {}

        field_dict.update({
            "min_idle_minutes": min_idle_minutes,
            "max_idle_hours": max_idle_hours,
            "max_cache_gib": max_cache_gib,
            "rootfs_unreferenced_hours": rootfs_unreferenced_hours,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        min_idle_minutes = d.pop("min_idle_minutes")

        max_idle_hours = d.pop("max_idle_hours")

        max_cache_gib = d.pop("max_cache_gib")

        rootfs_unreferenced_hours = d.pop("rootfs_unreferenced_hours")

        node_image_gc_settings = cls(
            min_idle_minutes=min_idle_minutes,
            max_idle_hours=max_idle_hours,
            max_cache_gib=max_cache_gib,
            rootfs_unreferenced_hours=rootfs_unreferenced_hours,
        )

        return node_image_gc_settings

