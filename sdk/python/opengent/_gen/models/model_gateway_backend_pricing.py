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

from ..models.model_gateway_backend_report_source import ModelGatewayBackendReportSource
from ..models.model_gateway_backend_report_warnings_item import (
  ModelGatewayBackendReportWarningsItem,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_model_pricing import ModelGatewayModelPricing
  from ..models.model_gateway_peak_window import ModelGatewayPeakWindow
  from ..models.model_gateway_rate_multiplier import ModelGatewayRateMultiplier





T = TypeVar("T", bound="ModelGatewayBackendPricing")



@_attrs_define
class ModelGatewayBackendPricing:
    """ 
        Attributes:
            source (ModelGatewayBackendReportSource):
            observed_at (datetime.datetime): Gateway 读取的时间（实时读取，不缓存）
            billing_scope (str):
            multipliers (list['ModelGatewayRateMultiplier']):
            backend_version (Union[Unset, str]): 后端报告的版本；读不到时省略
            warnings (Union[Unset, list[ModelGatewayBackendReportWarningsItem]]):
            peak_window (Union[Unset, ModelGatewayPeakWindow]):
            models (Union[Unset, list['ModelGatewayModelPricing']]): 按模型的计费参数（New API），最多 500 个
            models_truncated (Union[Unset, bool]):
     """

    source: ModelGatewayBackendReportSource
    observed_at: datetime.datetime
    billing_scope: str
    multipliers: list['ModelGatewayRateMultiplier']
    backend_version: Union[Unset, str] = UNSET
    warnings: Union[Unset, list[ModelGatewayBackendReportWarningsItem]] = UNSET
    peak_window: Union[Unset, 'ModelGatewayPeakWindow'] = UNSET
    models: Union[Unset, list['ModelGatewayModelPricing']] = UNSET
    models_truncated: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_model_pricing import ModelGatewayModelPricing
        from ..models.model_gateway_peak_window import ModelGatewayPeakWindow
        from ..models.model_gateway_rate_multiplier import ModelGatewayRateMultiplier
        source = self.source.value

        observed_at = self.observed_at.isoformat()

        billing_scope = self.billing_scope

        multipliers = []
        for multipliers_item_data in self.multipliers:
            multipliers_item = multipliers_item_data.to_dict()
            multipliers.append(multipliers_item)



        backend_version = self.backend_version

        warnings: Union[Unset, list[str]] = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = []
            for warnings_item_data in self.warnings:
                warnings_item = warnings_item_data.value
                warnings.append(warnings_item)



        peak_window: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.peak_window, Unset):
            peak_window = self.peak_window.to_dict()

        models: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.models, Unset):
            models = []
            for models_item_data in self.models:
                models_item = models_item_data.to_dict()
                models.append(models_item)



        models_truncated = self.models_truncated


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "source": source,
            "observed_at": observed_at,
            "billing_scope": billing_scope,
            "multipliers": multipliers,
        })
        if backend_version is not UNSET:
            field_dict["backend_version"] = backend_version
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if peak_window is not UNSET:
            field_dict["peak_window"] = peak_window
        if models is not UNSET:
            field_dict["models"] = models
        if models_truncated is not UNSET:
            field_dict["models_truncated"] = models_truncated

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_model_pricing import ModelGatewayModelPricing
        from ..models.model_gateway_peak_window import ModelGatewayPeakWindow
        from ..models.model_gateway_rate_multiplier import ModelGatewayRateMultiplier
        d = dict(src_dict)
        source = ModelGatewayBackendReportSource(d.pop("source"))




        observed_at = isoparse(d.pop("observed_at"))




        billing_scope = d.pop("billing_scope")

        multipliers = []
        _multipliers = d.pop("multipliers")
        for multipliers_item_data in (_multipliers):
            multipliers_item = ModelGatewayRateMultiplier.from_dict(multipliers_item_data)



            multipliers.append(multipliers_item)


        backend_version = d.pop("backend_version", UNSET)

        warnings = []
        _warnings = d.pop("warnings", UNSET)
        for warnings_item_data in (_warnings or []):
            warnings_item = ModelGatewayBackendReportWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        _peak_window = d.pop("peak_window", UNSET)
        peak_window: Union[Unset, ModelGatewayPeakWindow]
        if isinstance(_peak_window,  Unset):
            peak_window = UNSET
        else:
            peak_window = ModelGatewayPeakWindow.from_dict(_peak_window)




        models = []
        _models = d.pop("models", UNSET)
        for models_item_data in (_models or []):
            models_item = ModelGatewayModelPricing.from_dict(models_item_data)



            models.append(models_item)


        models_truncated = d.pop("models_truncated", UNSET)

        model_gateway_backend_pricing = cls(
            source=source,
            observed_at=observed_at,
            billing_scope=billing_scope,
            multipliers=multipliers,
            backend_version=backend_version,
            warnings=warnings,
            peak_window=peak_window,
            models=models,
            models_truncated=models_truncated,
        )


        model_gateway_backend_pricing.additional_properties = d
        return model_gateway_backend_pricing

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
