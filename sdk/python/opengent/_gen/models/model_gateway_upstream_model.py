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

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayUpstreamModel")



@_attrs_define
class ModelGatewayUpstreamModel:
    """ 
        Attributes:
            id (str): 上游模型 ID（发布模型目录条目时的 `backend_model`）
            display_name (Union[Unset, str]): 上游给出的显示名；没有或与 ID 相同时省略
            context_tokens (Union[Unset, int]): 上游声明的上下文长度；没有声明时省略
     """

    id: str
    display_name: Union[Unset, str] = UNSET
    context_tokens: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        display_name = self.display_name

        context_tokens = self.context_tokens


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
        })
        if display_name is not UNSET:
            field_dict["display_name"] = display_name
        if context_tokens is not UNSET:
            field_dict["context_tokens"] = context_tokens

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        display_name = d.pop("display_name", UNSET)

        context_tokens = d.pop("context_tokens", UNSET)

        model_gateway_upstream_model = cls(
            id=id,
            display_name=display_name,
            context_tokens=context_tokens,
        )


        model_gateway_upstream_model.additional_properties = d
        return model_gateway_upstream_model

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
