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
  from ..models.quotas import Quotas





T = TypeVar("T", bound="SetTenantPlanRequest")



@_attrs_define
class SetTenantPlanRequest:
    """ 
        Attributes:
            plan_id (str):
            quota_overrides (Quotas): 配额（需求文档 §6.6）。缺少的键表示不限制（或在覆盖中表示不覆盖）。
     """

    plan_id: str
    quota_overrides: 'Quotas'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.quotas import Quotas
        plan_id = self.plan_id

        quota_overrides = self.quota_overrides.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "plan_id": plan_id,
            "quota_overrides": quota_overrides,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.quotas import Quotas
        d = dict(src_dict)
        plan_id = d.pop("plan_id")

        quota_overrides = Quotas.from_dict(d.pop("quota_overrides"))




        set_tenant_plan_request = cls(
            plan_id=plan_id,
            quota_overrides=quota_overrides,
        )


        set_tenant_plan_request.additional_properties = d
        return set_tenant_plan_request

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
