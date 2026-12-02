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

from ..models.system_component_status import SystemComponentStatus
from ..models.system_status_item_key import SystemStatusItemKey
from ..types import UNSET, Unset

T = TypeVar("T", bound="SystemStatusItem")



@_attrs_define
class SystemStatusItem:
    """ 
        Attributes:
            key (SystemStatusItemKey): 检查项标识：租户区 `GET /system-status` 始终返回 `platform`（平台服务汇总）及租户相关的
                `targets`、`model_gateway`、`egress`；
                平台区 `GET /platform/overview` 返回底层组件明细
                `database`、`queue`、`tunnel`、`model_gateway`、`object_store`、`registry`、`image_build` 与 `pool_targets`。
            status (SystemComponentStatus): 组件或检查项状态：正常、降级、未启用（或未接入）、未知
            ready_count (Union[Unset, int]): 就绪数量（如 `targets` 或 `pool_targets` 的就绪执行目标数）
            total_count (Union[Unset, int]): 总数量（如 `targets` 或 `pool_targets` 的执行目标总数）
     """

    key: SystemStatusItemKey
    status: SystemComponentStatus
    ready_count: Union[Unset, int] = UNSET
    total_count: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        key = self.key.value

        status = self.status.value

        ready_count = self.ready_count

        total_count = self.total_count


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "key": key,
            "status": status,
        })
        if ready_count is not UNSET:
            field_dict["ready_count"] = ready_count
        if total_count is not UNSET:
            field_dict["total_count"] = total_count

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        key = SystemStatusItemKey(d.pop("key"))




        status = SystemComponentStatus(d.pop("status"))




        ready_count = d.pop("ready_count", UNSET)

        total_count = d.pop("total_count", UNSET)

        system_status_item = cls(
            key=key,
            status=status,
            ready_count=ready_count,
            total_count=total_count,
        )


        system_status_item.additional_properties = d
        return system_status_item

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
