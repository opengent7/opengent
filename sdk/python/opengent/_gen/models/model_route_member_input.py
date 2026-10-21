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
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.model_route_member_input_protocol import ModelRouteMemberInputProtocol
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelRouteMemberInput")



@_attrs_define
class ModelRouteMemberInput:
    """ 
        Attributes:
            provider_id (str):
            backend_model (str):
            protocol (ModelRouteMemberInputProtocol):
            backend_route_ref (Union[Unset, str]):
            weight (Union[Unset, int]): 缺省为 1；`weighted` 策略按权重比例分配请求（成员下的每个账户都按成员权重计），`order` 策略下不使用
     """

    provider_id: str
    backend_model: str
    protocol: ModelRouteMemberInputProtocol
    backend_route_ref: Union[Unset, str] = UNSET
    weight: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        backend_model = self.backend_model

        protocol = self.protocol.value

        backend_route_ref = self.backend_route_ref

        weight = self.weight


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "provider_id": provider_id,
            "backend_model": backend_model,
            "protocol": protocol,
        })
        if backend_route_ref is not UNSET:
            field_dict["backend_route_ref"] = backend_route_ref
        if weight is not UNSET:
            field_dict["weight"] = weight

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider_id = d.pop("provider_id")

        backend_model = d.pop("backend_model")

        protocol = ModelRouteMemberInputProtocol(d.pop("protocol"))




        backend_route_ref = d.pop("backend_route_ref", UNSET)

        weight = d.pop("weight", UNSET)

        model_route_member_input = cls(
            provider_id=provider_id,
            backend_model=backend_model,
            protocol=protocol,
            backend_route_ref=backend_route_ref,
            weight=weight,
        )


        model_route_member_input.additional_properties = d
        return model_route_member_input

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
