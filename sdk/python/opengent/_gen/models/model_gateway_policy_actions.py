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

from ..models.model_gateway_policy_effort import ModelGatewayPolicyEffort
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayPolicyActions")



@_attrs_define
class ModelGatewayPolicyActions:
    """ 命中后执行的受控动作；至少配置一项，且 `deny` 不能与其他改写动作同时配置

        Attributes:
            deny (Union[Unset, bool]): 派发前以 HTTP 403 `POLICY_DENIED` 拒绝请求，不调用上游
            cap_max_tokens (Union[Unset, int]): 在纯内存中将输出 Token 上限封顶为该值（请求未设置时自动补齐）
            set_reasoning_effort (Union[Unset, ModelGatewayPolicyEffort]):
            prefer_provider_ids (Union[Unset, list[str]]): 优先尝试的连接 ID 列表（严格保留 `RoomySplit` 上下文窗口分区）
            require_pii_redaction (Union[Unset, bool]): 强制对命中流量启用纯内存规则 PII 脱敏回填（与 D-085 continuation 互斥）
     """

    deny: Union[Unset, bool] = UNSET
    cap_max_tokens: Union[Unset, int] = UNSET
    set_reasoning_effort: Union[Unset, ModelGatewayPolicyEffort] = UNSET
    prefer_provider_ids: Union[Unset, list[str]] = UNSET
    require_pii_redaction: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        deny = self.deny

        cap_max_tokens = self.cap_max_tokens

        set_reasoning_effort: Union[Unset, str] = UNSET
        if not isinstance(self.set_reasoning_effort, Unset):
            set_reasoning_effort = self.set_reasoning_effort.value


        prefer_provider_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.prefer_provider_ids, Unset):
            prefer_provider_ids = self.prefer_provider_ids



        require_pii_redaction = self.require_pii_redaction


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if deny is not UNSET:
            field_dict["deny"] = deny
        if cap_max_tokens is not UNSET:
            field_dict["cap_max_tokens"] = cap_max_tokens
        if set_reasoning_effort is not UNSET:
            field_dict["set_reasoning_effort"] = set_reasoning_effort
        if prefer_provider_ids is not UNSET:
            field_dict["prefer_provider_ids"] = prefer_provider_ids
        if require_pii_redaction is not UNSET:
            field_dict["require_pii_redaction"] = require_pii_redaction

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        deny = d.pop("deny", UNSET)

        cap_max_tokens = d.pop("cap_max_tokens", UNSET)

        _set_reasoning_effort = d.pop("set_reasoning_effort", UNSET)
        set_reasoning_effort: Union[Unset, ModelGatewayPolicyEffort]
        if isinstance(_set_reasoning_effort,  Unset):
            set_reasoning_effort = UNSET
        else:
            set_reasoning_effort = ModelGatewayPolicyEffort(_set_reasoning_effort)




        prefer_provider_ids = cast(list[str], d.pop("prefer_provider_ids", UNSET))


        require_pii_redaction = d.pop("require_pii_redaction", UNSET)

        model_gateway_policy_actions = cls(
            deny=deny,
            cap_max_tokens=cap_max_tokens,
            set_reasoning_effort=set_reasoning_effort,
            prefer_provider_ids=prefer_provider_ids,
            require_pii_redaction=require_pii_redaction,
        )


        model_gateway_policy_actions.additional_properties = d
        return model_gateway_policy_actions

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
