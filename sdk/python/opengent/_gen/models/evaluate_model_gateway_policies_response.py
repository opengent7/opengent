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

if TYPE_CHECKING:
  from ..models.model_gateway_policy_match import ModelGatewayPolicyMatch





T = TypeVar("T", bound="EvaluateModelGatewayPoliciesResponse")



@_attrs_define
class EvaluateModelGatewayPoliciesResponse:
    """ 
        Attributes:
            content_inspection_enabled (bool): 本租户当前是否已开启 `model_gateway_content_routing`（决定结构特征条件是否参与匹配）
            skipped_content_policies (int): 因租户未开启 `model_gateway_content_routing` 而跳过的结构特征策略条数
            denied (bool):
            require_pii_redaction (bool):
            matched (list['ModelGatewayPolicyMatch']):
            denied_by_policy_id (Union[Unset, str]):
            denied_by_policy_name (Union[Unset, str]):
            cap_max_tokens (Union[Unset, int]):
            set_reasoning_effort (Union[Unset, ModelGatewayPolicyEffort]):
            prefer_provider_ids (Union[Unset, list[str]]):
     """

    content_inspection_enabled: bool
    skipped_content_policies: int
    denied: bool
    require_pii_redaction: bool
    matched: list['ModelGatewayPolicyMatch']
    denied_by_policy_id: Union[Unset, str] = UNSET
    denied_by_policy_name: Union[Unset, str] = UNSET
    cap_max_tokens: Union[Unset, int] = UNSET
    set_reasoning_effort: Union[Unset, ModelGatewayPolicyEffort] = UNSET
    prefer_provider_ids: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_policy_match import ModelGatewayPolicyMatch
        content_inspection_enabled = self.content_inspection_enabled

        skipped_content_policies = self.skipped_content_policies

        denied = self.denied

        require_pii_redaction = self.require_pii_redaction

        matched = []
        for matched_item_data in self.matched:
            matched_item = matched_item_data.to_dict()
            matched.append(matched_item)



        denied_by_policy_id = self.denied_by_policy_id

        denied_by_policy_name = self.denied_by_policy_name

        cap_max_tokens = self.cap_max_tokens

        set_reasoning_effort: Union[Unset, str] = UNSET
        if not isinstance(self.set_reasoning_effort, Unset):
            set_reasoning_effort = self.set_reasoning_effort.value


        prefer_provider_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.prefer_provider_ids, Unset):
            prefer_provider_ids = self.prefer_provider_ids




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "content_inspection_enabled": content_inspection_enabled,
            "skipped_content_policies": skipped_content_policies,
            "denied": denied,
            "require_pii_redaction": require_pii_redaction,
            "matched": matched,
        })
        if denied_by_policy_id is not UNSET:
            field_dict["denied_by_policy_id"] = denied_by_policy_id
        if denied_by_policy_name is not UNSET:
            field_dict["denied_by_policy_name"] = denied_by_policy_name
        if cap_max_tokens is not UNSET:
            field_dict["cap_max_tokens"] = cap_max_tokens
        if set_reasoning_effort is not UNSET:
            field_dict["set_reasoning_effort"] = set_reasoning_effort
        if prefer_provider_ids is not UNSET:
            field_dict["prefer_provider_ids"] = prefer_provider_ids

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_policy_match import ModelGatewayPolicyMatch
        d = dict(src_dict)
        content_inspection_enabled = d.pop("content_inspection_enabled")

        skipped_content_policies = d.pop("skipped_content_policies")

        denied = d.pop("denied")

        require_pii_redaction = d.pop("require_pii_redaction")

        matched = []
        _matched = d.pop("matched")
        for matched_item_data in (_matched):
            matched_item = ModelGatewayPolicyMatch.from_dict(matched_item_data)



            matched.append(matched_item)


        denied_by_policy_id = d.pop("denied_by_policy_id", UNSET)

        denied_by_policy_name = d.pop("denied_by_policy_name", UNSET)

        cap_max_tokens = d.pop("cap_max_tokens", UNSET)

        _set_reasoning_effort = d.pop("set_reasoning_effort", UNSET)
        set_reasoning_effort: Union[Unset, ModelGatewayPolicyEffort]
        if isinstance(_set_reasoning_effort,  Unset):
            set_reasoning_effort = UNSET
        else:
            set_reasoning_effort = ModelGatewayPolicyEffort(_set_reasoning_effort)




        prefer_provider_ids = cast(list[str], d.pop("prefer_provider_ids", UNSET))


        evaluate_model_gateway_policies_response = cls(
            content_inspection_enabled=content_inspection_enabled,
            skipped_content_policies=skipped_content_policies,
            denied=denied,
            require_pii_redaction=require_pii_redaction,
            matched=matched,
            denied_by_policy_id=denied_by_policy_id,
            denied_by_policy_name=denied_by_policy_name,
            cap_max_tokens=cap_max_tokens,
            set_reasoning_effort=set_reasoning_effort,
            prefer_provider_ids=prefer_provider_ids,
        )


        evaluate_model_gateway_policies_response.additional_properties = d
        return evaluate_model_gateway_policies_response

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
