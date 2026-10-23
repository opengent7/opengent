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

T = TypeVar("T", bound="Quotas")



@_attrs_define
class Quotas:
    """ 配额（需求文档 §6.6）。缺少的键表示不限制（或在覆盖中表示不覆盖）。

        Attributes:
            instances (Union[Unset, int]): 租户实例总数上限
            running_instances (Union[Unset, int]): 租户同时运行实例数上限
            cpu_cores (Union[Unset, int]): 运行中实例的 CPU 核数总量上限
            memory_gib (Union[Unset, int]): 运行中实例的内存总量上限（GiB）
            storage_gib (Union[Unset, int]): 存储总量上限（GiB，含休眠实例）
            member_instances (Union[Unset, int]): 每个成员的实例数默认上限
            member_running_instances (Union[Unset, int]): 每个成员同时运行实例数默认上限
            custom_images (Union[Unset, int]): 租户自定义镜像数上限（默认套餐 10）
            image_storage_gib (Union[Unset, int]): 自定义镜像存储上限（GiB，只计新增层；默认套餐 20）
            image_build_minutes (Union[Unset, int]): 每月镜像构建分钟上限（默认套餐 600）
     """

    instances: Union[Unset, int] = UNSET
    running_instances: Union[Unset, int] = UNSET
    cpu_cores: Union[Unset, int] = UNSET
    memory_gib: Union[Unset, int] = UNSET
    storage_gib: Union[Unset, int] = UNSET
    member_instances: Union[Unset, int] = UNSET
    member_running_instances: Union[Unset, int] = UNSET
    custom_images: Union[Unset, int] = UNSET
    image_storage_gib: Union[Unset, int] = UNSET
    image_build_minutes: Union[Unset, int] = UNSET





    def to_dict(self) -> dict[str, Any]:
        instances = self.instances

        running_instances = self.running_instances

        cpu_cores = self.cpu_cores

        memory_gib = self.memory_gib

        storage_gib = self.storage_gib

        member_instances = self.member_instances

        member_running_instances = self.member_running_instances

        custom_images = self.custom_images

        image_storage_gib = self.image_storage_gib

        image_build_minutes = self.image_build_minutes


        field_dict: dict[str, Any] = {}

        field_dict.update({
        })
        if instances is not UNSET:
            field_dict["instances"] = instances
        if running_instances is not UNSET:
            field_dict["running_instances"] = running_instances
        if cpu_cores is not UNSET:
            field_dict["cpu_cores"] = cpu_cores
        if memory_gib is not UNSET:
            field_dict["memory_gib"] = memory_gib
        if storage_gib is not UNSET:
            field_dict["storage_gib"] = storage_gib
        if member_instances is not UNSET:
            field_dict["member_instances"] = member_instances
        if member_running_instances is not UNSET:
            field_dict["member_running_instances"] = member_running_instances
        if custom_images is not UNSET:
            field_dict["custom_images"] = custom_images
        if image_storage_gib is not UNSET:
            field_dict["image_storage_gib"] = image_storage_gib
        if image_build_minutes is not UNSET:
            field_dict["image_build_minutes"] = image_build_minutes

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        instances = d.pop("instances", UNSET)

        running_instances = d.pop("running_instances", UNSET)

        cpu_cores = d.pop("cpu_cores", UNSET)

        memory_gib = d.pop("memory_gib", UNSET)

        storage_gib = d.pop("storage_gib", UNSET)

        member_instances = d.pop("member_instances", UNSET)

        member_running_instances = d.pop("member_running_instances", UNSET)

        custom_images = d.pop("custom_images", UNSET)

        image_storage_gib = d.pop("image_storage_gib", UNSET)

        image_build_minutes = d.pop("image_build_minutes", UNSET)

        quotas = cls(
            instances=instances,
            running_instances=running_instances,
            cpu_cores=cpu_cores,
            memory_gib=memory_gib,
            storage_gib=storage_gib,
            member_instances=member_instances,
            member_running_instances=member_running_instances,
            custom_images=custom_images,
            image_storage_gib=image_storage_gib,
            image_build_minutes=image_build_minutes,
        )

        return quotas

