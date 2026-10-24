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
from ..models.model_gateway_backend_usage_unit import ModelGatewayBackendUsageUnit
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_usage_day import ModelGatewayUsageDay
  from ..models.model_gateway_usage_model import ModelGatewayUsageModel
  from ..models.model_gateway_usage_total import ModelGatewayUsageTotal





T = TypeVar("T", bound="ModelGatewayBackendUsage")



@_attrs_define
class ModelGatewayBackendUsage:
    """ 
        Attributes:
            source (ModelGatewayBackendReportSource):
            observed_at (datetime.datetime): Gateway 读取的时间（实时读取，不缓存）
            unit (ModelGatewayBackendUsageUnit):
            from_ (datetime.date):
            to (datetime.date):
            totals (list['ModelGatewayUsageTotal']):
            daily (list['ModelGatewayUsageDay']):
            models (list['ModelGatewayUsageModel']):
            backend_version (Union[Unset, str]): 后端报告的版本；读不到时省略
            warnings (Union[Unset, list[ModelGatewayBackendReportWarningsItem]]):
     """

    source: ModelGatewayBackendReportSource
    observed_at: datetime.datetime
    unit: ModelGatewayBackendUsageUnit
    from_: datetime.date
    to: datetime.date
    totals: list['ModelGatewayUsageTotal']
    daily: list['ModelGatewayUsageDay']
    models: list['ModelGatewayUsageModel']
    backend_version: Union[Unset, str] = UNSET
    warnings: Union[Unset, list[ModelGatewayBackendReportWarningsItem]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_usage_day import ModelGatewayUsageDay
        from ..models.model_gateway_usage_model import ModelGatewayUsageModel
        from ..models.model_gateway_usage_total import ModelGatewayUsageTotal
        source = self.source.value

        observed_at = self.observed_at.isoformat()

        unit = self.unit.value

        from_ = self.from_.isoformat()

        to = self.to.isoformat()

        totals = []
        for totals_item_data in self.totals:
            totals_item = totals_item_data.to_dict()
            totals.append(totals_item)



        daily = []
        for daily_item_data in self.daily:
            daily_item = daily_item_data.to_dict()
            daily.append(daily_item)



        models = []
        for models_item_data in self.models:
            models_item = models_item_data.to_dict()
            models.append(models_item)



        backend_version = self.backend_version

        warnings: Union[Unset, list[str]] = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = []
            for warnings_item_data in self.warnings:
                warnings_item = warnings_item_data.value
                warnings.append(warnings_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "source": source,
            "observed_at": observed_at,
            "unit": unit,
            "from": from_,
            "to": to,
            "totals": totals,
            "daily": daily,
            "models": models,
        })
        if backend_version is not UNSET:
            field_dict["backend_version"] = backend_version
        if warnings is not UNSET:
            field_dict["warnings"] = warnings

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_usage_day import ModelGatewayUsageDay
        from ..models.model_gateway_usage_model import ModelGatewayUsageModel
        from ..models.model_gateway_usage_total import ModelGatewayUsageTotal
        d = dict(src_dict)
        source = ModelGatewayBackendReportSource(d.pop("source"))




        observed_at = isoparse(d.pop("observed_at"))




        unit = ModelGatewayBackendUsageUnit(d.pop("unit"))




        from_ = isoparse(d.pop("from")).date()




        to = isoparse(d.pop("to")).date()




        totals = []
        _totals = d.pop("totals")
        for totals_item_data in (_totals):
            totals_item = ModelGatewayUsageTotal.from_dict(totals_item_data)



            totals.append(totals_item)


        daily = []
        _daily = d.pop("daily")
        for daily_item_data in (_daily):
            daily_item = ModelGatewayUsageDay.from_dict(daily_item_data)



            daily.append(daily_item)


        models = []
        _models = d.pop("models")
        for models_item_data in (_models):
            models_item = ModelGatewayUsageModel.from_dict(models_item_data)



            models.append(models_item)


        backend_version = d.pop("backend_version", UNSET)

        warnings = []
        _warnings = d.pop("warnings", UNSET)
        for warnings_item_data in (_warnings or []):
            warnings_item = ModelGatewayBackendReportWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        model_gateway_backend_usage = cls(
            source=source,
            observed_at=observed_at,
            unit=unit,
            from_=from_,
            to=to,
            totals=totals,
            daily=daily,
            models=models,
            backend_version=backend_version,
            warnings=warnings,
        )


        model_gateway_backend_usage.additional_properties = d
        return model_gateway_backend_usage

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
