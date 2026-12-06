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

from ..models.model_gateway_policy_caller_kind import ModelGatewayPolicyCallerKind
from ..models.model_gateway_policy_protocol import ModelGatewayPolicyProtocol
from ..types import UNSET, Unset

T = TypeVar("T", bound="EvaluateModelGatewayPoliciesRequest")



@_attrs_define
class EvaluateModelGatewayPoliciesRequest:
    """ 
        Attributes:
            caller_kind (Union[Unset, ModelGatewayPolicyCallerKind]):
            project_id (Union[Unset, str]):
            route_group_id (Union[Unset, str]):
            model_slug (Union[Unset, str]):
            protocol (Union[Unset, ModelGatewayPolicyProtocol]):
            stream (Union[Unset, bool]):
            request_bytes (Union[Unset, int]):
            evaluated_at (Union[Unset, datetime.datetime]): 模拟评估使用的 UTC 时间；省略时取服务端当前 UTC 时间
            has_tools (Union[Unset, bool]):
            has_images (Union[Unset, bool]):
            message_chars (Union[Unset, int]):
     """

    caller_kind: Union[Unset, ModelGatewayPolicyCallerKind] = UNSET
    project_id: Union[Unset, str] = UNSET
    route_group_id: Union[Unset, str] = UNSET
    model_slug: Union[Unset, str] = UNSET
    protocol: Union[Unset, ModelGatewayPolicyProtocol] = UNSET
    stream: Union[Unset, bool] = UNSET
    request_bytes: Union[Unset, int] = UNSET
    evaluated_at: Union[Unset, datetime.datetime] = UNSET
    has_tools: Union[Unset, bool] = UNSET
    has_images: Union[Unset, bool] = UNSET
    message_chars: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        caller_kind: Union[Unset, str] = UNSET
        if not isinstance(self.caller_kind, Unset):
            caller_kind = self.caller_kind.value


        project_id = self.project_id

        route_group_id = self.route_group_id

        model_slug = self.model_slug

        protocol: Union[Unset, str] = UNSET
        if not isinstance(self.protocol, Unset):
            protocol = self.protocol.value


        stream = self.stream

        request_bytes = self.request_bytes

        evaluated_at: Union[Unset, str] = UNSET
        if not isinstance(self.evaluated_at, Unset):
            evaluated_at = self.evaluated_at.isoformat()

        has_tools = self.has_tools

        has_images = self.has_images

        message_chars = self.message_chars


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if caller_kind is not UNSET:
            field_dict["caller_kind"] = caller_kind
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if route_group_id is not UNSET:
            field_dict["route_group_id"] = route_group_id
        if model_slug is not UNSET:
            field_dict["model_slug"] = model_slug
        if protocol is not UNSET:
            field_dict["protocol"] = protocol
        if stream is not UNSET:
            field_dict["stream"] = stream
        if request_bytes is not UNSET:
            field_dict["request_bytes"] = request_bytes
        if evaluated_at is not UNSET:
            field_dict["evaluated_at"] = evaluated_at
        if has_tools is not UNSET:
            field_dict["has_tools"] = has_tools
        if has_images is not UNSET:
            field_dict["has_images"] = has_images
        if message_chars is not UNSET:
            field_dict["message_chars"] = message_chars

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        _caller_kind = d.pop("caller_kind", UNSET)
        caller_kind: Union[Unset, ModelGatewayPolicyCallerKind]
        if isinstance(_caller_kind,  Unset):
            caller_kind = UNSET
        else:
            caller_kind = ModelGatewayPolicyCallerKind(_caller_kind)




        project_id = d.pop("project_id", UNSET)

        route_group_id = d.pop("route_group_id", UNSET)

        model_slug = d.pop("model_slug", UNSET)

        _protocol = d.pop("protocol", UNSET)
        protocol: Union[Unset, ModelGatewayPolicyProtocol]
        if isinstance(_protocol,  Unset):
            protocol = UNSET
        else:
            protocol = ModelGatewayPolicyProtocol(_protocol)




        stream = d.pop("stream", UNSET)

        request_bytes = d.pop("request_bytes", UNSET)

        _evaluated_at = d.pop("evaluated_at", UNSET)
        evaluated_at: Union[Unset, datetime.datetime]
        if isinstance(_evaluated_at,  Unset):
            evaluated_at = UNSET
        else:
            evaluated_at = isoparse(_evaluated_at)




        has_tools = d.pop("has_tools", UNSET)

        has_images = d.pop("has_images", UNSET)

        message_chars = d.pop("message_chars", UNSET)

        evaluate_model_gateway_policies_request = cls(
            caller_kind=caller_kind,
            project_id=project_id,
            route_group_id=route_group_id,
            model_slug=model_slug,
            protocol=protocol,
            stream=stream,
            request_bytes=request_bytes,
            evaluated_at=evaluated_at,
            has_tools=has_tools,
            has_images=has_images,
            message_chars=message_chars,
        )


        evaluate_model_gateway_policies_request.additional_properties = d
        return evaluate_model_gateway_policies_request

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
