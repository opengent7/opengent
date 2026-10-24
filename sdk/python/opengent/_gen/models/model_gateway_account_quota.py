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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_model_quota import ModelGatewayModelQuota
  from ..models.model_gateway_quota_signal import ModelGatewayQuotaSignal





T = TypeVar("T", bound="ModelGatewayAccountQuota")



@_attrs_define
class ModelGatewayAccountQuota:
    """ 一个上游账户的额度水位（只有摘要后的 ID、脱敏标签与供应商）

        Attributes:
            account_id (str):
            signals (list['ModelGatewayQuotaSignal']):
            label (Union[Unset, str]):
            provider (Union[Unset, str]):
            observed_at (Union[Unset, datetime.datetime]):
            models (Union[Unset, list['ModelGatewayModelQuota']]):
     """

    account_id: str
    signals: list['ModelGatewayQuotaSignal']
    label: Union[Unset, str] = UNSET
    provider: Union[Unset, str] = UNSET
    observed_at: Union[Unset, datetime.datetime] = UNSET
    models: Union[Unset, list['ModelGatewayModelQuota']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_model_quota import ModelGatewayModelQuota
        from ..models.model_gateway_quota_signal import ModelGatewayQuotaSignal
        account_id = self.account_id

        signals = []
        for signals_item_data in self.signals:
            signals_item = signals_item_data.to_dict()
            signals.append(signals_item)



        label = self.label

        provider = self.provider

        observed_at: Union[Unset, str] = UNSET
        if not isinstance(self.observed_at, Unset):
            observed_at = self.observed_at.isoformat()

        models: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.models, Unset):
            models = []
            for models_item_data in self.models:
                models_item = models_item_data.to_dict()
                models.append(models_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "account_id": account_id,
            "signals": signals,
        })
        if label is not UNSET:
            field_dict["label"] = label
        if provider is not UNSET:
            field_dict["provider"] = provider
        if observed_at is not UNSET:
            field_dict["observed_at"] = observed_at
        if models is not UNSET:
            field_dict["models"] = models

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_model_quota import ModelGatewayModelQuota
        from ..models.model_gateway_quota_signal import ModelGatewayQuotaSignal
        d = dict(src_dict)
        account_id = d.pop("account_id")

        signals = []
        _signals = d.pop("signals")
        for signals_item_data in (_signals):
            signals_item = ModelGatewayQuotaSignal.from_dict(signals_item_data)



            signals.append(signals_item)


        label = d.pop("label", UNSET)

        provider = d.pop("provider", UNSET)

        _observed_at = d.pop("observed_at", UNSET)
        observed_at: Union[Unset, datetime.datetime]
        if isinstance(_observed_at,  Unset):
            observed_at = UNSET
        else:
            observed_at = isoparse(_observed_at)




        models = []
        _models = d.pop("models", UNSET)
        for models_item_data in (_models or []):
            models_item = ModelGatewayModelQuota.from_dict(models_item_data)



            models.append(models_item)


        model_gateway_account_quota = cls(
            account_id=account_id,
            signals=signals,
            label=label,
            provider=provider,
            observed_at=observed_at,
            models=models,
        )


        model_gateway_account_quota.additional_properties = d
        return model_gateway_account_quota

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
