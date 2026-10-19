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

if TYPE_CHECKING:
  from ..models.effective_lifecycle_policy_member_idle_timeout import (
    EffectiveLifecyclePolicyMemberIdleTimeout,
  )
  from ..models.effective_lifecycle_policy_sources import (
    EffectiveLifecyclePolicySources,
  )
  from ..models.lifecycle_values import LifecycleValues





T = TypeVar("T", bound="EffectiveLifecyclePolicy")



@_attrs_define
class EffectiveLifecyclePolicy:
    """ 
        Attributes:
            values (LifecycleValues):
            sources (EffectiveLifecyclePolicySources): 每个字段的值来自哪一层（platform 为平台默认）
            member_idle_timeout (EffectiveLifecyclePolicyMemberIdleTimeout):
            hibernate_at (Union[Unset, datetime.datetime]): 按 instance_id
                查询且实例运行中、会自动休眠时，按最近活跃时间与存活时间预计的休眠时间；实例内仍有回合、终端命令等活跃时会推迟
     """

    values: 'LifecycleValues'
    sources: 'EffectiveLifecyclePolicySources'
    member_idle_timeout: 'EffectiveLifecyclePolicyMemberIdleTimeout'
    hibernate_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.effective_lifecycle_policy_member_idle_timeout import (
          EffectiveLifecyclePolicyMemberIdleTimeout,
        )
        from ..models.effective_lifecycle_policy_sources import (
          EffectiveLifecyclePolicySources,
        )
        from ..models.lifecycle_values import LifecycleValues
        values = self.values.to_dict()

        sources = self.sources.to_dict()

        member_idle_timeout = self.member_idle_timeout.to_dict()

        hibernate_at: Union[Unset, str] = UNSET
        if not isinstance(self.hibernate_at, Unset):
            hibernate_at = self.hibernate_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "values": values,
            "sources": sources,
            "member_idle_timeout": member_idle_timeout,
        })
        if hibernate_at is not UNSET:
            field_dict["hibernate_at"] = hibernate_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.effective_lifecycle_policy_member_idle_timeout import (
          EffectiveLifecyclePolicyMemberIdleTimeout,
        )
        from ..models.effective_lifecycle_policy_sources import (
          EffectiveLifecyclePolicySources,
        )
        from ..models.lifecycle_values import LifecycleValues
        d = dict(src_dict)
        values = LifecycleValues.from_dict(d.pop("values"))




        sources = EffectiveLifecyclePolicySources.from_dict(d.pop("sources"))




        member_idle_timeout = EffectiveLifecyclePolicyMemberIdleTimeout.from_dict(d.pop("member_idle_timeout"))




        _hibernate_at = d.pop("hibernate_at", UNSET)
        hibernate_at: Union[Unset, datetime.datetime]
        if isinstance(_hibernate_at,  Unset):
            hibernate_at = UNSET
        else:
            hibernate_at = isoparse(_hibernate_at)




        effective_lifecycle_policy = cls(
            values=values,
            sources=sources,
            member_idle_timeout=member_idle_timeout,
            hibernate_at=hibernate_at,
        )


        effective_lifecycle_policy.additional_properties = d
        return effective_lifecycle_policy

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
