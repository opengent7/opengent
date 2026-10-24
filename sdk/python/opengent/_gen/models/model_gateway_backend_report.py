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

T = TypeVar("T", bound="ModelGatewayBackendReport")



@_attrs_define
class ModelGatewayBackendReport:
    """ 后端上报结果的公共字段：来源恒为 `backend_reported`（不用于结算，不进入 OpenGent 账本）。

        Attributes:
            source (ModelGatewayBackendReportSource):
            observed_at (datetime.datetime): Gateway 读取的时间（实时读取，不缓存）
            backend_version (Union[Unset, str]): 后端报告的版本；读不到时省略
            warnings (Union[Unset, list[ModelGatewayBackendReportWarningsItem]]):
     """

    source: ModelGatewayBackendReportSource
    observed_at: datetime.datetime
    backend_version: Union[Unset, str] = UNSET
    warnings: Union[Unset, list[ModelGatewayBackendReportWarningsItem]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        source = self.source.value

        observed_at = self.observed_at.isoformat()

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
        })
        if backend_version is not UNSET:
            field_dict["backend_version"] = backend_version
        if warnings is not UNSET:
            field_dict["warnings"] = warnings

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        source = ModelGatewayBackendReportSource(d.pop("source"))




        observed_at = isoparse(d.pop("observed_at"))




        backend_version = d.pop("backend_version", UNSET)

        warnings = []
        _warnings = d.pop("warnings", UNSET)
        for warnings_item_data in (_warnings or []):
            warnings_item = ModelGatewayBackendReportWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        model_gateway_backend_report = cls(
            source=source,
            observed_at=observed_at,
            backend_version=backend_version,
            warnings=warnings,
        )


        model_gateway_backend_report.additional_properties = d
        return model_gateway_backend_report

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
