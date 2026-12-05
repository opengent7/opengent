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

from ..models.model_route_content_rule_reasoning_effort import (
    ModelRouteContentRuleReasoningEffort,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelRouteContentRule")



@_attrs_define
class ModelRouteContentRule:
    """ 规则意图路由条目（D-122 / D-124）：按请求特征纯内存匹配并优先选择指定成员与可选推理强度。

        Attributes:
            name (str):
            target_member_index (int):
            has_tools (Union[Unset, bool]):
            has_images (Union[Unset, bool]):
            min_message_chars (Union[Unset, int]):
            max_message_chars (Union[Unset, int]):
            keywords (Union[Unset, list[str]]):
            target_member_ref (Union[Unset, str]): 可选的稳定成员 ID 引用（`mrm_...`）；存在时优先于 `target_member_index`，并在发布时编译为快照下标（D-124）
            reasoning_effort (Union[Unset, ModelRouteContentRuleReasoningEffort]):
     """

    name: str
    target_member_index: int
    has_tools: Union[Unset, bool] = UNSET
    has_images: Union[Unset, bool] = UNSET
    min_message_chars: Union[Unset, int] = UNSET
    max_message_chars: Union[Unset, int] = UNSET
    keywords: Union[Unset, list[str]] = UNSET
    target_member_ref: Union[Unset, str] = UNSET
    reasoning_effort: Union[Unset, ModelRouteContentRuleReasoningEffort] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        target_member_index = self.target_member_index

        has_tools = self.has_tools

        has_images = self.has_images

        min_message_chars = self.min_message_chars

        max_message_chars = self.max_message_chars

        keywords: Union[Unset, list[str]] = UNSET
        if not isinstance(self.keywords, Unset):
            keywords = self.keywords



        target_member_ref = self.target_member_ref

        reasoning_effort: Union[Unset, str] = UNSET
        if not isinstance(self.reasoning_effort, Unset):
            reasoning_effort = self.reasoning_effort.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "target_member_index": target_member_index,
        })
        if has_tools is not UNSET:
            field_dict["has_tools"] = has_tools
        if has_images is not UNSET:
            field_dict["has_images"] = has_images
        if min_message_chars is not UNSET:
            field_dict["min_message_chars"] = min_message_chars
        if max_message_chars is not UNSET:
            field_dict["max_message_chars"] = max_message_chars
        if keywords is not UNSET:
            field_dict["keywords"] = keywords
        if target_member_ref is not UNSET:
            field_dict["target_member_ref"] = target_member_ref
        if reasoning_effort is not UNSET:
            field_dict["reasoning_effort"] = reasoning_effort

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        target_member_index = d.pop("target_member_index")

        has_tools = d.pop("has_tools", UNSET)

        has_images = d.pop("has_images", UNSET)

        min_message_chars = d.pop("min_message_chars", UNSET)

        max_message_chars = d.pop("max_message_chars", UNSET)

        keywords = cast(list[str], d.pop("keywords", UNSET))


        target_member_ref = d.pop("target_member_ref", UNSET)

        _reasoning_effort = d.pop("reasoning_effort", UNSET)
        reasoning_effort: Union[Unset, ModelRouteContentRuleReasoningEffort]
        if isinstance(_reasoning_effort,  Unset):
            reasoning_effort = UNSET
        else:
            reasoning_effort = ModelRouteContentRuleReasoningEffort(_reasoning_effort)




        model_route_content_rule = cls(
            name=name,
            target_member_index=target_member_index,
            has_tools=has_tools,
            has_images=has_images,
            min_message_chars=min_message_chars,
            max_message_chars=max_message_chars,
            keywords=keywords,
            target_member_ref=target_member_ref,
            reasoning_effort=reasoning_effort,
        )


        model_route_content_rule.additional_properties = d
        return model_route_content_rule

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
