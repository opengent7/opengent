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

from ..models.model_route_affinity_mode import ModelRouteAffinityMode
from ..models.model_route_group_status import ModelRouteGroupStatus
from ..models.model_route_sink_mode import ModelRouteSinkMode
from ..models.model_route_strategy import ModelRouteStrategy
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
            status (ModelRouteGroupStatus):
            draft_version (int): 草稿版本，每次修改与发布时递增；修改与发布时作为 `expected_version`
            members (list['ModelRouteMember']): 草稿成员（按优先级排序）；请求路由只读取发布版本
            allowed_project_ids (list[str]): 可用的项目；空表示全部项目
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            affinity_mode (Union[Unset, ModelRouteAffinityMode]):
                会话粘连模式（D-124）：`auto`（缓存新鲜时保持）、`session`（整会话保持）、`turn`（仅单轮工具调用内保持）、`off`（每次重新路由）、`strict`（严格固定，不切换到其他候选）
            sink_mode (Union[Unset, ModelRouteSinkMode]): 限流（429）后顺序处理（D-124）：`sink`（沉底到队列末尾）、`keep`（冷却结束保持原位）；`rotate` /
                `weighted` / `manual` 下忽略
            first_token_timeout_sec (Union[Unset, int]): 流式请求非末尾候选等待首内容事件的超时秒数（0 表示始终等待，D-124）
            patience_sec (Union[Unset, int]): 全部候选临时繁忙时首字节前静默重试的最长秒数（0 表示不重试，D-124）
            manual_member_ref (Union[Unset, str]): `manual` 模式下选中的成员 ID（`mrm_...`）
            published_draft_version (Union[Unset, int]): 最近一次发布对应的草稿版本；未发布时省略
            has_unpublished_changes (Union[Unset, bool]): 草稿是否包含尚未发布到线上版本的改动（D-124）
            content_routing (Union[Unset, ModelRouteContentRouting]): 路由组可选的内容路由策略（需租户开启 `model_gateway_content_routing`
                才生效；生效时与 D-085 有状态 continuation 互斥）。
            published_revision_id (Union[Unset, str]): 当前发布版本；从未发布时省略
            published_at (Union[Unset, datetime.datetime]):
     """

    id: str
    name: str
    model_slug: str
    description: str
    strategy: ModelRouteStrategy
    status: ModelRouteGroupStatus
    draft_version: int
    members: list['ModelRouteMember']
    allowed_project_ids: list[str]
    created_at: datetime.datetime
    updated_at: datetime.datetime
    affinity_mode: Union[Unset, ModelRouteAffinityMode] = UNSET
    sink_mode: Union[Unset, ModelRouteSinkMode] = UNSET
    first_token_timeout_sec: Union[Unset, int] = UNSET
    patience_sec: Union[Unset, int] = UNSET
    manual_member_ref: Union[Unset, str] = UNSET
    published_draft_version: Union[Unset, int] = UNSET
    has_unpublished_changes: Union[Unset, bool] = UNSET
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

        affinity_mode: Union[Unset, str] = UNSET
        if not isinstance(self.affinity_mode, Unset):
            affinity_mode = self.affinity_mode.value


        sink_mode: Union[Unset, str] = UNSET
        if not isinstance(self.sink_mode, Unset):
            sink_mode = self.sink_mode.value


        first_token_timeout_sec = self.first_token_timeout_sec

        patience_sec = self.patience_sec

        manual_member_ref = self.manual_member_ref

        published_draft_version = self.published_draft_version

        has_unpublished_changes = self.has_unpublished_changes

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
        if published_draft_version is not UNSET:
            field_dict["published_draft_version"] = published_draft_version
        if has_unpublished_changes is not UNSET:
            field_dict["has_unpublished_changes"] = has_unpublished_changes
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

        strategy = ModelRouteStrategy(d.pop("strategy"))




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

        published_draft_version = d.pop("published_draft_version", UNSET)

        has_unpublished_changes = d.pop("has_unpublished_changes", UNSET)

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
            affinity_mode=affinity_mode,
            sink_mode=sink_mode,
            first_token_timeout_sec=first_token_timeout_sec,
            patience_sec=patience_sec,
            manual_member_ref=manual_member_ref,
            published_draft_version=published_draft_version,
            has_unpublished_changes=has_unpublished_changes,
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
