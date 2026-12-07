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

from ..models.model_gateway_policy_caller_kind import ModelGatewayPolicyCallerKind
from ..models.model_gateway_policy_protocol import ModelGatewayPolicyProtocol
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_policy_time_window_utc import (
    ModelGatewayPolicyTimeWindowUTC,
  )





T = TypeVar("T", bound="ModelGatewayPolicyConditions")



@_attrs_define
class ModelGatewayPolicyConditions:
    """ 声明式匹配条件（跨字段逻辑与、数组内逻辑或；无正则、无脚本）

        Attributes:
            caller_kinds (Union[Unset, list[ModelGatewayPolicyCallerKind]]):
            project_ids (Union[Unset, list[str]]):
            route_group_ids (Union[Unset, list[str]]):
            model_slugs (Union[Unset, list[str]]): 精确模型名或带单个尾部 `*` 的前缀模式（如 `claude-*`）
            protocols (Union[Unset, list[ModelGatewayPolicyProtocol]]):
            stream (Union[Unset, bool]):
            request_bytes_gt (Union[Unset, int]):
            time_window_utc (Union[Unset, ModelGatewayPolicyTimeWindowUTC]): 按 UTC 整点小时表示的时间窗 `[start_hour,
                end_hour)`；`start_hour > end_hour` 表示跨零点区间
            has_tools (Union[Unset, bool]): 瞬态内存结构信号；仅在租户开启 `model_gateway_content_routing` 时生效
            has_images (Union[Unset, bool]): 瞬态内存结构信号；仅在租户开启 `model_gateway_content_routing` 时生效
            min_message_chars (Union[Unset, int]): 瞬态内存结构信号；仅在租户开启 `model_gateway_content_routing` 时生效
            max_message_chars (Union[Unset, int]): 瞬态内存结构信号；仅在租户开启 `model_gateway_content_routing` 时生效
     """

    caller_kinds: Union[Unset, list[ModelGatewayPolicyCallerKind]] = UNSET
    project_ids: Union[Unset, list[str]] = UNSET
    route_group_ids: Union[Unset, list[str]] = UNSET
    model_slugs: Union[Unset, list[str]] = UNSET
    protocols: Union[Unset, list[ModelGatewayPolicyProtocol]] = UNSET
    stream: Union[Unset, bool] = UNSET
    request_bytes_gt: Union[Unset, int] = UNSET
    time_window_utc: Union[Unset, 'ModelGatewayPolicyTimeWindowUTC'] = UNSET
    has_tools: Union[Unset, bool] = UNSET
    has_images: Union[Unset, bool] = UNSET
    min_message_chars: Union[Unset, int] = UNSET
    max_message_chars: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_policy_time_window_utc import (
          ModelGatewayPolicyTimeWindowUTC,
        )
        caller_kinds: Union[Unset, list[str]] = UNSET
        if not isinstance(self.caller_kinds, Unset):
            caller_kinds = []
            for caller_kinds_item_data in self.caller_kinds:
                caller_kinds_item = caller_kinds_item_data.value
                caller_kinds.append(caller_kinds_item)



        project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.project_ids, Unset):
            project_ids = self.project_ids



        route_group_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.route_group_ids, Unset):
            route_group_ids = self.route_group_ids



        model_slugs: Union[Unset, list[str]] = UNSET
        if not isinstance(self.model_slugs, Unset):
            model_slugs = self.model_slugs



        protocols: Union[Unset, list[str]] = UNSET
        if not isinstance(self.protocols, Unset):
            protocols = []
            for protocols_item_data in self.protocols:
                protocols_item = protocols_item_data.value
                protocols.append(protocols_item)



        stream = self.stream

        request_bytes_gt = self.request_bytes_gt

        time_window_utc: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.time_window_utc, Unset):
            time_window_utc = self.time_window_utc.to_dict()

        has_tools = self.has_tools

        has_images = self.has_images

        min_message_chars = self.min_message_chars

        max_message_chars = self.max_message_chars


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if caller_kinds is not UNSET:
            field_dict["caller_kinds"] = caller_kinds
        if project_ids is not UNSET:
            field_dict["project_ids"] = project_ids
        if route_group_ids is not UNSET:
            field_dict["route_group_ids"] = route_group_ids
        if model_slugs is not UNSET:
            field_dict["model_slugs"] = model_slugs
        if protocols is not UNSET:
            field_dict["protocols"] = protocols
        if stream is not UNSET:
            field_dict["stream"] = stream
        if request_bytes_gt is not UNSET:
            field_dict["request_bytes_gt"] = request_bytes_gt
        if time_window_utc is not UNSET:
            field_dict["time_window_utc"] = time_window_utc
        if has_tools is not UNSET:
            field_dict["has_tools"] = has_tools
        if has_images is not UNSET:
            field_dict["has_images"] = has_images
        if min_message_chars is not UNSET:
            field_dict["min_message_chars"] = min_message_chars
        if max_message_chars is not UNSET:
            field_dict["max_message_chars"] = max_message_chars

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_policy_time_window_utc import (
          ModelGatewayPolicyTimeWindowUTC,
        )
        d = dict(src_dict)
        caller_kinds = []
        _caller_kinds = d.pop("caller_kinds", UNSET)
        for caller_kinds_item_data in (_caller_kinds or []):
            caller_kinds_item = ModelGatewayPolicyCallerKind(caller_kinds_item_data)



            caller_kinds.append(caller_kinds_item)


        project_ids = cast(list[str], d.pop("project_ids", UNSET))


        route_group_ids = cast(list[str], d.pop("route_group_ids", UNSET))


        model_slugs = cast(list[str], d.pop("model_slugs", UNSET))


        protocols = []
        _protocols = d.pop("protocols", UNSET)
        for protocols_item_data in (_protocols or []):
            protocols_item = ModelGatewayPolicyProtocol(protocols_item_data)



            protocols.append(protocols_item)


        stream = d.pop("stream", UNSET)

        request_bytes_gt = d.pop("request_bytes_gt", UNSET)

        _time_window_utc = d.pop("time_window_utc", UNSET)
        time_window_utc: Union[Unset, ModelGatewayPolicyTimeWindowUTC]
        if isinstance(_time_window_utc,  Unset):
            time_window_utc = UNSET
        else:
            time_window_utc = ModelGatewayPolicyTimeWindowUTC.from_dict(_time_window_utc)




        has_tools = d.pop("has_tools", UNSET)

        has_images = d.pop("has_images", UNSET)

        min_message_chars = d.pop("min_message_chars", UNSET)

        max_message_chars = d.pop("max_message_chars", UNSET)

        model_gateway_policy_conditions = cls(
            caller_kinds=caller_kinds,
            project_ids=project_ids,
            route_group_ids=route_group_ids,
            model_slugs=model_slugs,
            protocols=protocols,
            stream=stream,
            request_bytes_gt=request_bytes_gt,
            time_window_utc=time_window_utc,
            has_tools=has_tools,
            has_images=has_images,
            min_message_chars=min_message_chars,
            max_message_chars=max_message_chars,
        )


        model_gateway_policy_conditions.additional_properties = d
        return model_gateway_policy_conditions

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
