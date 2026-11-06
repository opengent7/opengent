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

from ..models.model_key_model_protocol import ModelKeyModelProtocol
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelKeyModel")



@_attrs_define
class ModelKeyModel:
    """ 
        Attributes:
            protocol (ModelKeyModelProtocol):
            slug (str): 请求中使用的模型名（路由组的对外模型名）
            name (Union[Unset, str]): 显示名
     """

    protocol: ModelKeyModelProtocol
    slug: str
    name: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        protocol = self.protocol.value

        slug = self.slug

        name = self.name


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "protocol": protocol,
            "slug": slug,
        })
        if name is not UNSET:
            field_dict["name"] = name

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        protocol = ModelKeyModelProtocol(d.pop("protocol"))




        slug = d.pop("slug")

        name = d.pop("name", UNSET)

        model_key_model = cls(
            protocol=protocol,
            slug=slug,
            name=name,
        )


        model_key_model.additional_properties = d
        return model_key_model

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
