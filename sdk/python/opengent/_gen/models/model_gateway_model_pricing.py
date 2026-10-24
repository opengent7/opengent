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

from ..models.model_gateway_model_pricing_billing_mode import (
    ModelGatewayModelPricingBillingMode,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayModelPricing")



@_attrs_define
class ModelGatewayModelPricing:
    """ 后端对一个模型的计费参数（十进制字符串，后端原值）

        Attributes:
            model (str):
            billing_mode (ModelGatewayModelPricingBillingMode): `ratio` 按 Token（额度 = Token ×
                模型倍率，输出另乘补全倍率，再乘分组倍率）；`per_request` 按次价格
            model_ratio (Union[Unset, str]):
            completion_ratio (Union[Unset, str]):
            model_price (Union[Unset, str]):
            cache_ratio (Union[Unset, str]):
            cache_write_ratio (Union[Unset, str]):
            groups (Union[Unset, list[str]]): 可用该模型的分组（只含调用者可用的分组）
     """

    model: str
    billing_mode: ModelGatewayModelPricingBillingMode
    model_ratio: Union[Unset, str] = UNSET
    completion_ratio: Union[Unset, str] = UNSET
    model_price: Union[Unset, str] = UNSET
    cache_ratio: Union[Unset, str] = UNSET
    cache_write_ratio: Union[Unset, str] = UNSET
    groups: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        model = self.model

        billing_mode = self.billing_mode.value

        model_ratio = self.model_ratio

        completion_ratio = self.completion_ratio

        model_price = self.model_price

        cache_ratio = self.cache_ratio

        cache_write_ratio = self.cache_write_ratio

        groups: Union[Unset, list[str]] = UNSET
        if not isinstance(self.groups, Unset):
            groups = self.groups




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "model": model,
            "billing_mode": billing_mode,
        })
        if model_ratio is not UNSET:
            field_dict["model_ratio"] = model_ratio
        if completion_ratio is not UNSET:
            field_dict["completion_ratio"] = completion_ratio
        if model_price is not UNSET:
            field_dict["model_price"] = model_price
        if cache_ratio is not UNSET:
            field_dict["cache_ratio"] = cache_ratio
        if cache_write_ratio is not UNSET:
            field_dict["cache_write_ratio"] = cache_write_ratio
        if groups is not UNSET:
            field_dict["groups"] = groups

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        model = d.pop("model")

        billing_mode = ModelGatewayModelPricingBillingMode(d.pop("billing_mode"))




        model_ratio = d.pop("model_ratio", UNSET)

        completion_ratio = d.pop("completion_ratio", UNSET)

        model_price = d.pop("model_price", UNSET)

        cache_ratio = d.pop("cache_ratio", UNSET)

        cache_write_ratio = d.pop("cache_write_ratio", UNSET)

        groups = cast(list[str], d.pop("groups", UNSET))


        model_gateway_model_pricing = cls(
            model=model,
            billing_mode=billing_mode,
            model_ratio=model_ratio,
            completion_ratio=completion_ratio,
            model_price=model_price,
            cache_ratio=cache_ratio,
            cache_write_ratio=cache_write_ratio,
            groups=groups,
        )


        model_gateway_model_pricing.additional_properties = d
        return model_gateway_model_pricing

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
