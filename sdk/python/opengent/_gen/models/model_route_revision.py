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
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.model_route_revision_strategy import ModelRouteRevisionStrategy
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_route_member import ModelRouteMember





T = TypeVar("T", bound="ModelRouteRevision")



@_attrs_define
class ModelRouteRevision:
    """ 路由组的不可变发布版本（完整的策略与成员快照，不含凭据）

        Attributes:
            id (str):
            route_group_id (str):
            revision_no (int):
            strategy (ModelRouteRevisionStrategy): `order` 按成员顺序依次尝试；`weighted` 按成员权重平滑加权轮转，失败时按成员顺序切换到其他候选
            members (list['ModelRouteMember']):
            published_by (str): 发布者；用户已删除时为空
            published_at (datetime.datetime):
     """

    id: str
    route_group_id: str
    revision_no: int
    strategy: ModelRouteRevisionStrategy
    members: list['ModelRouteMember']
    published_by: str
    published_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_route_member import ModelRouteMember
        id = self.id

        route_group_id = self.route_group_id

        revision_no = self.revision_no

        strategy = self.strategy.value

        members = []
        for members_item_data in self.members:
            members_item = members_item_data.to_dict()
            members.append(members_item)



        published_by = self.published_by

        published_at = self.published_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "route_group_id": route_group_id,
            "revision_no": revision_no,
            "strategy": strategy,
            "members": members,
            "published_by": published_by,
            "published_at": published_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_route_member import ModelRouteMember
        d = dict(src_dict)
        id = d.pop("id")

        route_group_id = d.pop("route_group_id")

        revision_no = d.pop("revision_no")

        strategy = ModelRouteRevisionStrategy(d.pop("strategy"))




        members = []
        _members = d.pop("members")
        for members_item_data in (_members):
            members_item = ModelRouteMember.from_dict(members_item_data)



            members.append(members_item)


        published_by = d.pop("published_by")

        published_at = isoparse(d.pop("published_at"))




        model_route_revision = cls(
            id=id,
            route_group_id=route_group_id,
            revision_no=revision_no,
            strategy=strategy,
            members=members,
            published_by=published_by,
            published_at=published_at,
        )


        model_route_revision.additional_properties = d
        return model_route_revision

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
