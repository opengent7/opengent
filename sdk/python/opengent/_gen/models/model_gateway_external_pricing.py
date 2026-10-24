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

from ..models.model_gateway_management_error_class import (
  ModelGatewayManagementErrorClass,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_backend_pricing import ModelGatewayBackendPricing





T = TypeVar("T", bound="ModelGatewayExternalPricing")



@_attrs_define
class ModelGatewayExternalPricing:
    """ 
        Attributes:
            ok (bool):
            checked_at (datetime.datetime):
            error_class (Union[Unset, ModelGatewayManagementErrorClass]):
                管理读取失败的分类（只有类别）：连接测试的分类之外，`management_not_configured` 需要管理凭据而连接没有、`management_forbidden` 后端拒绝
                凭据（之后同一凭据熔断，直到凭据被更新）、`isolation_required` 需要 self / dedicated 级别而连接不满足隔离条件、`backend_precondition`
                后端前置条件未满足（如 Sub2API 合规确认）。
            pricing (Union[Unset, ModelGatewayBackendPricing]):
     """

    ok: bool
    checked_at: datetime.datetime
    error_class: Union[Unset, ModelGatewayManagementErrorClass] = UNSET
    pricing: Union[Unset, 'ModelGatewayBackendPricing'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_backend_pricing import ModelGatewayBackendPricing
        ok = self.ok

        checked_at = self.checked_at.isoformat()

        error_class: Union[Unset, str] = UNSET
        if not isinstance(self.error_class, Unset):
            error_class = self.error_class.value


        pricing: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.pricing, Unset):
            pricing = self.pricing.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "checked_at": checked_at,
        })
        if error_class is not UNSET:
            field_dict["error_class"] = error_class
        if pricing is not UNSET:
            field_dict["pricing"] = pricing

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_backend_pricing import ModelGatewayBackendPricing
        d = dict(src_dict)
        ok = d.pop("ok")

        checked_at = isoparse(d.pop("checked_at"))




        _error_class = d.pop("error_class", UNSET)
        error_class: Union[Unset, ModelGatewayManagementErrorClass]
        if isinstance(_error_class,  Unset):
            error_class = UNSET
        else:
            error_class = ModelGatewayManagementErrorClass(_error_class)




        _pricing = d.pop("pricing", UNSET)
        pricing: Union[Unset, ModelGatewayBackendPricing]
        if isinstance(_pricing,  Unset):
            pricing = UNSET
        else:
            pricing = ModelGatewayBackendPricing.from_dict(_pricing)




        model_gateway_external_pricing = cls(
            ok=ok,
            checked_at=checked_at,
            error_class=error_class,
            pricing=pricing,
        )


        model_gateway_external_pricing.additional_properties = d
        return model_gateway_external_pricing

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
