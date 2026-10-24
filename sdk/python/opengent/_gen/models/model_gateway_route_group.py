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

T = TypeVar("T", bound="ModelGatewayRouteGroup")



@_attrs_define
class ModelGatewayRouteGroup:
    """ 
        Attributes:
            name (str):
            ratio (Union[Unset, str]): 调用者使用该分组的倍率；自动分组省略
            auto (Union[Unset, bool]): 自动分组（按后端规则选择实际分组，没有固定倍率）
            platform (Union[Unset, str]): 分组的平台（Sub2API，dedicated）
            status (Union[Unset, str]): 分组的状态（Sub2API，dedicated）
     """

    name: str
    ratio: Union[Unset, str] = UNSET
    auto: Union[Unset, bool] = UNSET
    platform: Union[Unset, str] = UNSET
    status: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        ratio = self.ratio

        auto = self.auto

        platform = self.platform

        status = self.status


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
        })
        if ratio is not UNSET:
            field_dict["ratio"] = ratio
        if auto is not UNSET:
            field_dict["auto"] = auto
        if platform is not UNSET:
            field_dict["platform"] = platform
        if status is not UNSET:
            field_dict["status"] = status

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        ratio = d.pop("ratio", UNSET)

        auto = d.pop("auto", UNSET)

        platform = d.pop("platform", UNSET)

        status = d.pop("status", UNSET)

        model_gateway_route_group = cls(
            name=name,
            ratio=ratio,
            auto=auto,
            platform=platform,
            status=status,
        )


        model_gateway_route_group.additional_properties = d
        return model_gateway_route_group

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
