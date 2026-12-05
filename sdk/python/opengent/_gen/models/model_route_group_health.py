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

from ..models.model_route_group_health_route_group_status import (
  ModelRouteGroupHealthRouteGroupStatus,
)
from ..models.model_route_strategy import ModelRouteStrategy
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_route_member_health import ModelRouteMemberHealth





T = TypeVar("T", bound="ModelRouteGroupHealth")



@_attrs_define
class ModelRouteGroupHealth:
    """ 路由组实时健康快照（D-125）。

        Attributes:
            route_group_id (str):
            published (bool):
            route_group_status (ModelRouteGroupHealthRouteGroupStatus):
            strategy (ModelRouteStrategy): 路由模式（D-124，与 Magpie 对齐）：
                - `order`：按顺序依次尝试
                - `weighted`：按成员权重平滑加权轮转
                - `rotate`：轮询，每个新回合轮换到下一候选
                - `least_used`：最少使用优先（1 小时半衰期衰减 Token 用量）
                - `fastest`：速度优先（近期首内容耗时 TTFT 与输出速度 TPS 估算）
                - `cheapest`：最便宜优先（按目录价格排序）
                - `free_first`：免费优先（$0 目录条目优先）
                - `free_cheapest`：免费优先，再按最便宜
                - `small_context_first`：小上下文优先（选能容纳请求的最小上下文窗口）
                - `drain`：用尽切换（停留在当前候选直到额度耗尽再切换下一个）
                - `manual`：手动指定（固定发往 `manual_member_ref` 对应成员及其账户，暂不评估规则）
            gateway_reachable (bool):
            checked_at (datetime.datetime):
            members (list['ModelRouteMemberHealth']):
            revision_id (Union[Unset, str]):
            revision_no (Union[Unset, int]):
            gateway_instance_id (Union[Unset, str]): 本次健康采样命中的 Gateway 副本标识；多副本部署下可透传给重置接口的 `expected_gateway_instance_id`
                作为前置条件，避免清理命中其他副本
     """

    route_group_id: str
    published: bool
    route_group_status: ModelRouteGroupHealthRouteGroupStatus
    strategy: ModelRouteStrategy
    gateway_reachable: bool
    checked_at: datetime.datetime
    members: list['ModelRouteMemberHealth']
    revision_id: Union[Unset, str] = UNSET
    revision_no: Union[Unset, int] = UNSET
    gateway_instance_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_route_member_health import ModelRouteMemberHealth
        route_group_id = self.route_group_id

        published = self.published

        route_group_status = self.route_group_status.value

        strategy = self.strategy.value

        gateway_reachable = self.gateway_reachable

        checked_at = self.checked_at.isoformat()

        members = []
        for members_item_data in self.members:
            members_item = members_item_data.to_dict()
            members.append(members_item)



        revision_id = self.revision_id

        revision_no = self.revision_no

        gateway_instance_id = self.gateway_instance_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "route_group_id": route_group_id,
            "published": published,
            "route_group_status": route_group_status,
            "strategy": strategy,
            "gateway_reachable": gateway_reachable,
            "checked_at": checked_at,
            "members": members,
        })
        if revision_id is not UNSET:
            field_dict["revision_id"] = revision_id
        if revision_no is not UNSET:
            field_dict["revision_no"] = revision_no
        if gateway_instance_id is not UNSET:
            field_dict["gateway_instance_id"] = gateway_instance_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_route_member_health import ModelRouteMemberHealth
        d = dict(src_dict)
        route_group_id = d.pop("route_group_id")

        published = d.pop("published")

        route_group_status = ModelRouteGroupHealthRouteGroupStatus(d.pop("route_group_status"))




        strategy = ModelRouteStrategy(d.pop("strategy"))




        gateway_reachable = d.pop("gateway_reachable")

        checked_at = isoparse(d.pop("checked_at"))




        members = []
        _members = d.pop("members")
        for members_item_data in (_members):
            members_item = ModelRouteMemberHealth.from_dict(members_item_data)



            members.append(members_item)


        revision_id = d.pop("revision_id", UNSET)

        revision_no = d.pop("revision_no", UNSET)

        gateway_instance_id = d.pop("gateway_instance_id", UNSET)

        model_route_group_health = cls(
            route_group_id=route_group_id,
            published=published,
            route_group_status=route_group_status,
            strategy=strategy,
            gateway_reachable=gateway_reachable,
            checked_at=checked_at,
            members=members,
            revision_id=revision_id,
            revision_no=revision_no,
            gateway_instance_id=gateway_instance_id,
        )


        model_route_group_health.additional_properties = d
        return model_route_group_health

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
