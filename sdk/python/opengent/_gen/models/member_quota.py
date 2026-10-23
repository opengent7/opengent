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
  from ..models.quota_limits import QuotaLimits
  from ..models.quota_usage import QuotaUsage





T = TypeVar("T", bound="MemberQuota")



@_attrs_define
class MemberQuota:
    """ 
        Attributes:
            override (QuotaLimits): 一级配额；省略的项不限制（在成员配额中表示沿用默认值）。`custom_images` 只用于租户与项目：项目级限制该项目的项目自用
                镜像数，租户级（来自套餐）限制全部镜像数；成员配额与成员默认配额不接受该项（`INVALID_ARGUMENT`）。
            effective (QuotaLimits): 一级配额；省略的项不限制（在成员配额中表示沿用默认值）。`custom_images` 只用于租户与项目：项目级限制该项目的项目自用
                镜像数，租户级（来自套餐）限制全部镜像数；成员配额与成员默认配额不接受该项（`INVALID_ARGUMENT`）。
            usage (QuotaUsage):
     """

    override: 'QuotaLimits'
    effective: 'QuotaLimits'
    usage: 'QuotaUsage'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.quota_limits import QuotaLimits
        from ..models.quota_usage import QuotaUsage
        override = self.override.to_dict()

        effective = self.effective.to_dict()

        usage = self.usage.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "override": override,
            "effective": effective,
            "usage": usage,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.quota_limits import QuotaLimits
        from ..models.quota_usage import QuotaUsage
        d = dict(src_dict)
        override = QuotaLimits.from_dict(d.pop("override"))




        effective = QuotaLimits.from_dict(d.pop("effective"))




        usage = QuotaUsage.from_dict(d.pop("usage"))




        member_quota = cls(
            override=override,
            effective=effective,
            usage=usage,
        )


        member_quota.additional_properties = d
        return member_quota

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
