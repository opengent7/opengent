import datetime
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
from dateutil.parser import isoparse

from ..types import UNSET, Unset

T = TypeVar("T", bound="TenantImageQuota")



@_attrs_define
class TenantImageQuota:
    """ 自定义镜像的租户配额与当前用量（plan-custom-images 5.3）。上限来自套餐与超级管理员的覆盖，省略表示不限制。

        Attributes:
            custom_images (int): 当前镜像数
            storage_bytes (int): 镜像存储占用：仍有产物的构建的新增层按 digest 在租户内去重后的压缩大小之和（与存储配额的判定口径相同）
            build_seconds (int): 本月（UTC 自然月）计入配额的构建耗时：只计手动与修订触发的构建，Runtime 发布或拉黑触发的自动重建不计
            build_period_start (datetime.datetime): 构建分钟的统计起点（本月 1 日 00:00 UTC）
            custom_images_limit (Union[Unset, int]):
            storage_limit_gib (Union[Unset, int]):
            build_minutes_limit (Union[Unset, int]): 每月构建分钟上限
     """

    custom_images: int
    storage_bytes: int
    build_seconds: int
    build_period_start: datetime.datetime
    custom_images_limit: Union[Unset, int] = UNSET
    storage_limit_gib: Union[Unset, int] = UNSET
    build_minutes_limit: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        custom_images = self.custom_images

        storage_bytes = self.storage_bytes

        build_seconds = self.build_seconds

        build_period_start = self.build_period_start.isoformat()

        custom_images_limit = self.custom_images_limit

        storage_limit_gib = self.storage_limit_gib

        build_minutes_limit = self.build_minutes_limit


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "custom_images": custom_images,
            "storage_bytes": storage_bytes,
            "build_seconds": build_seconds,
            "build_period_start": build_period_start,
        })
        if custom_images_limit is not UNSET:
            field_dict["custom_images_limit"] = custom_images_limit
        if storage_limit_gib is not UNSET:
            field_dict["storage_limit_gib"] = storage_limit_gib
        if build_minutes_limit is not UNSET:
            field_dict["build_minutes_limit"] = build_minutes_limit

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        custom_images = d.pop("custom_images")

        storage_bytes = d.pop("storage_bytes")

        build_seconds = d.pop("build_seconds")

        build_period_start = isoparse(d.pop("build_period_start"))




        custom_images_limit = d.pop("custom_images_limit", UNSET)

        storage_limit_gib = d.pop("storage_limit_gib", UNSET)

        build_minutes_limit = d.pop("build_minutes_limit", UNSET)

        tenant_image_quota = cls(
            custom_images=custom_images,
            storage_bytes=storage_bytes,
            build_seconds=build_seconds,
            build_period_start=build_period_start,
            custom_images_limit=custom_images_limit,
            storage_limit_gib=storage_limit_gib,
            build_minutes_limit=build_minutes_limit,
        )


        tenant_image_quota.additional_properties = d
        return tenant_image_quota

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
