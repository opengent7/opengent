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

from ..models.update_model_route_group_request_status import (
  UpdateModelRouteGroupRequestStatus,
)
from ..models.update_model_route_group_request_strategy import (
  UpdateModelRouteGroupRequestStrategy,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_route_content_routing import ModelRouteContentRouting
  from ..models.model_route_member_input import ModelRouteMemberInput





T = TypeVar("T", bound="UpdateModelRouteGroupRequest")



@_attrs_define
class UpdateModelRouteGroupRequest:
    """ 
        Attributes:
            name (Union[Unset, str]):
            model_slug (Union[Unset, str]):
            description (Union[Unset, str]):
            strategy (Union[Unset, UpdateModelRouteGroupRequestStrategy]): `order` 按成员顺序依次尝试；`weighted`
                按成员权重平滑加权轮转，失败时按成员顺序切换到其他候选
            status (Union[Unset, UpdateModelRouteGroupRequestStatus]):
            members (Union[Unset, list['ModelRouteMemberInput']]):
            allowed_project_ids (Union[Unset, list[str]]):
            content_routing (Union[Unset, ModelRouteContentRouting]): 路由组可选的内容路由策略（需租户开启 `model_gateway_content_routing`
                才生效；生效时与 D-085 有状态 continuation 互斥）。
            expected_version (Union[Unset, int]): 提供时要求等于当前 `draft_version`
     """

    name: Union[Unset, str] = UNSET
    model_slug: Union[Unset, str] = UNSET
    description: Union[Unset, str] = UNSET
    strategy: Union[Unset, UpdateModelRouteGroupRequestStrategy] = UNSET
    status: Union[Unset, UpdateModelRouteGroupRequestStatus] = UNSET
    members: Union[Unset, list['ModelRouteMemberInput']] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    content_routing: Union[Unset, 'ModelRouteContentRouting'] = UNSET
    expected_version: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_route_content_routing import ModelRouteContentRouting
        from ..models.model_route_member_input import ModelRouteMemberInput
        name = self.name

        model_slug = self.model_slug

        description = self.description

        strategy: Union[Unset, str] = UNSET
        if not isinstance(self.strategy, Unset):
            strategy = self.strategy.value


        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value


        members: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.members, Unset):
            members = []
            for members_item_data in self.members:
                members_item = members_item_data.to_dict()
                members.append(members_item)



        allowed_project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_project_ids, Unset):
            allowed_project_ids = self.allowed_project_ids



        content_routing: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.content_routing, Unset):
            content_routing = self.content_routing.to_dict()

        expected_version = self.expected_version


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if model_slug is not UNSET:
            field_dict["model_slug"] = model_slug
        if description is not UNSET:
            field_dict["description"] = description
        if strategy is not UNSET:
            field_dict["strategy"] = strategy
        if status is not UNSET:
            field_dict["status"] = status
        if members is not UNSET:
            field_dict["members"] = members
        if allowed_project_ids is not UNSET:
            field_dict["allowed_project_ids"] = allowed_project_ids
        if content_routing is not UNSET:
            field_dict["content_routing"] = content_routing
        if expected_version is not UNSET:
            field_dict["expected_version"] = expected_version

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_route_content_routing import ModelRouteContentRouting
        from ..models.model_route_member_input import ModelRouteMemberInput
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        model_slug = d.pop("model_slug", UNSET)

        description = d.pop("description", UNSET)

        _strategy = d.pop("strategy", UNSET)
        strategy: Union[Unset, UpdateModelRouteGroupRequestStrategy]
        if isinstance(_strategy,  Unset):
            strategy = UNSET
        else:
            strategy = UpdateModelRouteGroupRequestStrategy(_strategy)




        _status = d.pop("status", UNSET)
        status: Union[Unset, UpdateModelRouteGroupRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = UpdateModelRouteGroupRequestStatus(_status)




        members = []
        _members = d.pop("members", UNSET)
        for members_item_data in (_members or []):
            members_item = ModelRouteMemberInput.from_dict(members_item_data)



            members.append(members_item)


        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        _content_routing = d.pop("content_routing", UNSET)
        content_routing: Union[Unset, ModelRouteContentRouting]
        if isinstance(_content_routing,  Unset):
            content_routing = UNSET
        else:
            content_routing = ModelRouteContentRouting.from_dict(_content_routing)




        expected_version = d.pop("expected_version", UNSET)

        update_model_route_group_request = cls(
            name=name,
            model_slug=model_slug,
            description=description,
            strategy=strategy,
            status=status,
            members=members,
            allowed_project_ids=allowed_project_ids,
            content_routing=content_routing,
            expected_version=expected_version,
        )


        update_model_route_group_request.additional_properties = d
        return update_model_route_group_request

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
