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

from ..models.lifecycle_policy_level import LifecyclePolicyLevel
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.lifecycle_settings import LifecycleSettings





T = TypeVar("T", bound="LifecyclePolicy")



@_attrs_define
class LifecyclePolicy:
    """ 
        Attributes:
            level (LifecyclePolicyLevel):
            scope_id (str):
            settings (LifecycleSettings): 一层策略中设置的值；未出现的字段继承上一层
            bounded (bool): 由项目管理员设置，数值不能超过租户的生效值
            id (Union[Unset, str]): 该层没有保存策略时缺省
            updated_by (Union[Unset, str]):
            updated_at (Union[Unset, datetime.datetime]):
     """

    level: LifecyclePolicyLevel
    scope_id: str
    settings: 'LifecycleSettings'
    bounded: bool
    id: Union[Unset, str] = UNSET
    updated_by: Union[Unset, str] = UNSET
    updated_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.lifecycle_settings import LifecycleSettings
        level = self.level.value

        scope_id = self.scope_id

        settings = self.settings.to_dict()

        bounded = self.bounded

        id = self.id

        updated_by = self.updated_by

        updated_at: Union[Unset, str] = UNSET
        if not isinstance(self.updated_at, Unset):
            updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "level": level,
            "scope_id": scope_id,
            "settings": settings,
            "bounded": bounded,
        })
        if id is not UNSET:
            field_dict["id"] = id
        if updated_by is not UNSET:
            field_dict["updated_by"] = updated_by
        if updated_at is not UNSET:
            field_dict["updated_at"] = updated_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.lifecycle_settings import LifecycleSettings
        d = dict(src_dict)
        level = LifecyclePolicyLevel(d.pop("level"))




        scope_id = d.pop("scope_id")

        settings = LifecycleSettings.from_dict(d.pop("settings"))




        bounded = d.pop("bounded")

        id = d.pop("id", UNSET)

        updated_by = d.pop("updated_by", UNSET)

        _updated_at = d.pop("updated_at", UNSET)
        updated_at: Union[Unset, datetime.datetime]
        if isinstance(_updated_at,  Unset):
            updated_at = UNSET
        else:
            updated_at = isoparse(_updated_at)




        lifecycle_policy = cls(
            level=level,
            scope_id=scope_id,
            settings=settings,
            bounded=bounded,
            id=id,
            updated_by=updated_by,
            updated_at=updated_at,
        )


        lifecycle_policy.additional_properties = d
        return lifecycle_policy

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
