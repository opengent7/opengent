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

from ..models.model_route_affinity_mode import ModelRouteAffinityMode
from ..models.model_route_sink_mode import ModelRouteSinkMode
from ..models.model_route_strategy import ModelRouteStrategy
from ..models.update_model_route_group_request_status import (
  UpdateModelRouteGroupRequestStatus,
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
            strategy (Union[Unset, ModelRouteStrategy]): 路由模式（D-124，与 Magpie 对齐）：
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
            affinity_mode (Union[Unset, ModelRouteAffinityMode]):
                会话粘连模式（D-124）：`auto`（缓存新鲜时保持）、`session`（整会话保持）、`turn`（仅单轮工具调用内保持）、`off`（每次重新路由）、`strict`（严格固定，不切换到其他候选）
            sink_mode (Union[Unset, ModelRouteSinkMode]): 限流（429）后顺序处理（D-124）：`sink`（沉底到队列末尾）、`keep`（冷却结束保持原位）；`rotate` /
                `weighted` / `manual` 下忽略
            first_token_timeout_sec (Union[Unset, int]):
            patience_sec (Union[Unset, int]):
            manual_member_ref (Union[Unset, str]):
            status (Union[Unset, UpdateModelRouteGroupRequestStatus]):
            members (Union[Unset, list['ModelRouteMemberInput']]):
            allowed_project_ids (Union[Unset, list[str]]):
            content_routing (Union[Unset, ModelRouteContentRouting]): 路由组可选的内容路由策略（需租户开启 `model_gateway_content_routing`
                才生效；生效时与 D-085 有状态 continuation 互斥）。
            expected_version (Union[Unset, int]): 提供时要求等于当前 `draft_version`
            publish (Union[Unset, bool]): 为 true 时在更新草稿的同一事务内完成发布（需提供 `expected_version` 或由事务锁校验，失败整体回滚，D-124）
     """

    name: Union[Unset, str] = UNSET
    model_slug: Union[Unset, str] = UNSET
    description: Union[Unset, str] = UNSET
    strategy: Union[Unset, ModelRouteStrategy] = UNSET
    affinity_mode: Union[Unset, ModelRouteAffinityMode] = UNSET
    sink_mode: Union[Unset, ModelRouteSinkMode] = UNSET
    first_token_timeout_sec: Union[Unset, int] = UNSET
    patience_sec: Union[Unset, int] = UNSET
    manual_member_ref: Union[Unset, str] = UNSET
    status: Union[Unset, UpdateModelRouteGroupRequestStatus] = UNSET
    members: Union[Unset, list['ModelRouteMemberInput']] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    content_routing: Union[Unset, 'ModelRouteContentRouting'] = UNSET
    expected_version: Union[Unset, int] = UNSET
    publish: Union[Unset, bool] = UNSET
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


        affinity_mode: Union[Unset, str] = UNSET
        if not isinstance(self.affinity_mode, Unset):
            affinity_mode = self.affinity_mode.value


        sink_mode: Union[Unset, str] = UNSET
        if not isinstance(self.sink_mode, Unset):
            sink_mode = self.sink_mode.value


        first_token_timeout_sec = self.first_token_timeout_sec

        patience_sec = self.patience_sec

        manual_member_ref = self.manual_member_ref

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

        publish = self.publish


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
        if affinity_mode is not UNSET:
            field_dict["affinity_mode"] = affinity_mode
        if sink_mode is not UNSET:
            field_dict["sink_mode"] = sink_mode
        if first_token_timeout_sec is not UNSET:
            field_dict["first_token_timeout_sec"] = first_token_timeout_sec
        if patience_sec is not UNSET:
            field_dict["patience_sec"] = patience_sec
        if manual_member_ref is not UNSET:
            field_dict["manual_member_ref"] = manual_member_ref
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
        if publish is not UNSET:
            field_dict["publish"] = publish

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
        strategy: Union[Unset, ModelRouteStrategy]
        if isinstance(_strategy,  Unset):
            strategy = UNSET
        else:
            strategy = ModelRouteStrategy(_strategy)




        _affinity_mode = d.pop("affinity_mode", UNSET)
        affinity_mode: Union[Unset, ModelRouteAffinityMode]
        if isinstance(_affinity_mode,  Unset):
            affinity_mode = UNSET
        else:
            affinity_mode = ModelRouteAffinityMode(_affinity_mode)




        _sink_mode = d.pop("sink_mode", UNSET)
        sink_mode: Union[Unset, ModelRouteSinkMode]
        if isinstance(_sink_mode,  Unset):
            sink_mode = UNSET
        else:
            sink_mode = ModelRouteSinkMode(_sink_mode)




        first_token_timeout_sec = d.pop("first_token_timeout_sec", UNSET)

        patience_sec = d.pop("patience_sec", UNSET)

        manual_member_ref = d.pop("manual_member_ref", UNSET)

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

        publish = d.pop("publish", UNSET)

        update_model_route_group_request = cls(
            name=name,
            model_slug=model_slug,
            description=description,
            strategy=strategy,
            affinity_mode=affinity_mode,
            sink_mode=sink_mode,
            first_token_timeout_sec=first_token_timeout_sec,
            patience_sec=patience_sec,
            manual_member_ref=manual_member_ref,
            status=status,
            members=members,
            allowed_project_ids=allowed_project_ids,
            content_routing=content_routing,
            expected_version=expected_version,
            publish=publish,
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
