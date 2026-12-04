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

from ..models.model_route_group_status import ModelRouteGroupStatus
from ..models.model_route_group_strategy import ModelRouteGroupStrategy
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_route_content_routing import ModelRouteContentRouting
  from ..models.model_route_member import ModelRouteMember





T = TypeVar("T", bound="ModelRouteGroup")



@_attrs_define
class ModelRouteGroup:
    """ 
        Attributes:
            id (str):
            name (str):
            model_slug (str): 对外模型名，在租户内唯一
            description (str):
            strategy (ModelRouteGroupStrategy): `order` 按成员顺序依次尝试；`weighted` 按成员权重平滑加权轮转，失败时按成员顺序切换到其他候选
            status (ModelRouteGroupStatus):
            draft_version (int): 草稿版本，每次修改与发布时递增；修改与发布时作为 `expected_version`
            members (list['ModelRouteMember']): 草稿成员（按优先级排序）；请求路由只读取发布版本
            allowed_project_ids (list[str]): 可用的项目；空表示全部项目
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            content_routing (Union[Unset, ModelRouteContentRouting]): 路由组可选的内容路由策略（需租户开启 `model_gateway_content_routing`
                才生效；生效时与 D-085 有状态 continuation 互斥）。
            published_revision_id (Union[Unset, str]): 当前发布版本；从未发布时省略
            published_at (Union[Unset, datetime.datetime]):
     """

    id: str
    name: str
    model_slug: str
    description: str
    strategy: ModelRouteGroupStrategy
    status: ModelRouteGroupStatus
    draft_version: int
    members: list['ModelRouteMember']
    allowed_project_ids: list[str]
    created_at: datetime.datetime
    updated_at: datetime.datetime
    content_routing: Union[Unset, 'ModelRouteContentRouting'] = UNSET
    published_revision_id: Union[Unset, str] = UNSET
    published_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_route_content_routing import ModelRouteContentRouting
        from ..models.model_route_member import ModelRouteMember
        id = self.id

        name = self.name

        model_slug = self.model_slug

        description = self.description

        strategy = self.strategy.value

        status = self.status.value

        draft_version = self.draft_version

        members = []
        for members_item_data in self.members:
            members_item = members_item_data.to_dict()
            members.append(members_item)



        allowed_project_ids = self.allowed_project_ids



        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        content_routing: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.content_routing, Unset):
            content_routing = self.content_routing.to_dict()

        published_revision_id = self.published_revision_id

        published_at: Union[Unset, str] = UNSET
        if not isinstance(self.published_at, Unset):
            published_at = self.published_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "name": name,
            "model_slug": model_slug,
            "description": description,
            "strategy": strategy,
            "status": status,
            "draft_version": draft_version,
            "members": members,
            "allowed_project_ids": allowed_project_ids,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if content_routing is not UNSET:
            field_dict["content_routing"] = content_routing
        if published_revision_id is not UNSET:
            field_dict["published_revision_id"] = published_revision_id
        if published_at is not UNSET:
            field_dict["published_at"] = published_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_route_content_routing import ModelRouteContentRouting
        from ..models.model_route_member import ModelRouteMember
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        model_slug = d.pop("model_slug")

        description = d.pop("description")

        strategy = ModelRouteGroupStrategy(d.pop("strategy"))




        status = ModelRouteGroupStatus(d.pop("status"))




        draft_version = d.pop("draft_version")

        members = []
        _members = d.pop("members")
        for members_item_data in (_members):
            members_item = ModelRouteMember.from_dict(members_item_data)



            members.append(members_item)


        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids"))


        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        _content_routing = d.pop("content_routing", UNSET)
        content_routing: Union[Unset, ModelRouteContentRouting]
        if isinstance(_content_routing,  Unset):
            content_routing = UNSET
        else:
            content_routing = ModelRouteContentRouting.from_dict(_content_routing)




        published_revision_id = d.pop("published_revision_id", UNSET)

        _published_at = d.pop("published_at", UNSET)
        published_at: Union[Unset, datetime.datetime]
        if isinstance(_published_at,  Unset):
            published_at = UNSET
        else:
            published_at = isoparse(_published_at)




        model_route_group = cls(
            id=id,
            name=name,
            model_slug=model_slug,
            description=description,
            strategy=strategy,
            status=status,
            draft_version=draft_version,
            members=members,
            allowed_project_ids=allowed_project_ids,
            created_at=created_at,
            updated_at=updated_at,
            content_routing=content_routing,
            published_revision_id=published_revision_id,
            published_at=published_at,
        )


        model_route_group.additional_properties = d
        return model_route_group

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
