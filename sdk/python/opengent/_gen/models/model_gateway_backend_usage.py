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
  from ..models.model_gateway_usage_request import ModelGatewayUsageRequest
  from ..models.model_gateway_usage_total import ModelGatewayUsageTotal





T = TypeVar("T", bound="ModelGatewayBackendUsage")



@_attrs_define
class ModelGatewayBackendUsage:
    """ 
        Attributes:
            source (ModelGatewayBackendReportSource):
            observed_at (datetime.datetime): Gateway 读取的时间（实时读取，不缓存）
            unit (ModelGatewayBackendUsageUnit): 原始单位；`requests` 表示后端只上报请求数（CLIProxyAPI）
            from_ (datetime.date):
            to (datetime.date):
            totals (list['ModelGatewayUsageTotal']):
            daily (list['ModelGatewayUsageDay']):
            models (list['ModelGatewayUsageModel']):
            backend_version (Union[Unset, str]): 后端报告的版本；读不到时省略
            warnings (Union[Unset, list[ModelGatewayBackendReportWarningsItem]]):
            total_tokens_only (Union[Unset, bool]): 后端的聚合只有 Token 总数（New API）：合计、每日与按模型中的输入 / 输出 / 缓存 Token 为 0 表示未上报
            request_counts_only (Union[Unset, bool]): 后端只上报请求数（CLIProxyAPI）：Token 与费用为 0 表示未上报
            requests (Union[Unset, list['ModelGatewayUsageRequest']]): 范围内最近的请求明细（`usage.reconcile`：New API 的消费日志；Sub2API 在
                dedicated 级别时为连接分组的管理员用量），最多 100 条，
                最近的在前；后端不提供或连接不具备该级别时省略
            requests_truncated (Union[Unset, bool]): 范围内的请求多于返回的条数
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
    total_tokens_only: Union[Unset, bool] = UNSET
    request_counts_only: Union[Unset, bool] = UNSET
    requests: Union[Unset, list['ModelGatewayUsageRequest']] = UNSET
    requests_truncated: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_usage_day import ModelGatewayUsageDay
        from ..models.model_gateway_usage_model import ModelGatewayUsageModel
        from ..models.model_gateway_usage_request import ModelGatewayUsageRequest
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



        total_tokens_only = self.total_tokens_only

        request_counts_only = self.request_counts_only

        requests: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.requests, Unset):
            requests = []
            for requests_item_data in self.requests:
                requests_item = requests_item_data.to_dict()
                requests.append(requests_item)



        requests_truncated = self.requests_truncated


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
        if total_tokens_only is not UNSET:
            field_dict["total_tokens_only"] = total_tokens_only
        if request_counts_only is not UNSET:
            field_dict["request_counts_only"] = request_counts_only
        if requests is not UNSET:
            field_dict["requests"] = requests
        if requests_truncated is not UNSET:
            field_dict["requests_truncated"] = requests_truncated

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_usage_day import ModelGatewayUsageDay
        from ..models.model_gateway_usage_model import ModelGatewayUsageModel
        from ..models.model_gateway_usage_request import ModelGatewayUsageRequest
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


        total_tokens_only = d.pop("total_tokens_only", UNSET)

        request_counts_only = d.pop("request_counts_only", UNSET)

        requests = []
        _requests = d.pop("requests", UNSET)
        for requests_item_data in (_requests or []):
            requests_item = ModelGatewayUsageRequest.from_dict(requests_item_data)



            requests.append(requests_item)


        requests_truncated = d.pop("requests_truncated", UNSET)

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
            total_tokens_only=total_tokens_only,
            request_counts_only=request_counts_only,
            requests=requests,
            requests_truncated=requests_truncated,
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
