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
  from ..models.model_gateway_route_group import ModelGatewayRouteGroup





T = TypeVar("T", bound="ModelGatewayBackendRoutes")



@_attrs_define
class ModelGatewayBackendRoutes:
    """ 
        Attributes:
            source (ModelGatewayBackendReportSource):
            observed_at (datetime.datetime): Gateway 读取的时间（实时读取，不缓存）
            groups (list['ModelGatewayRouteGroup']):
            models (list[str]): 这些分组中启用的模型名，最多 500 个
            backend_version (Union[Unset, str]): 后端报告的版本；读不到时省略
            warnings (Union[Unset, list[ModelGatewayBackendReportWarningsItem]]):
            models_truncated (Union[Unset, bool]):
     """

    source: ModelGatewayBackendReportSource
    observed_at: datetime.datetime
    groups: list['ModelGatewayRouteGroup']
    models: list[str]
    backend_version: Union[Unset, str] = UNSET
    warnings: Union[Unset, list[ModelGatewayBackendReportWarningsItem]] = UNSET
    models_truncated: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_route_group import ModelGatewayRouteGroup
        source = self.source.value

        observed_at = self.observed_at.isoformat()

        groups = []
        for groups_item_data in self.groups:
            groups_item = groups_item_data.to_dict()
            groups.append(groups_item)



        models = self.models



        backend_version = self.backend_version

        warnings: Union[Unset, list[str]] = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = []
            for warnings_item_data in self.warnings:
                warnings_item = warnings_item_data.value
                warnings.append(warnings_item)



        models_truncated = self.models_truncated


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "source": source,
            "observed_at": observed_at,
            "groups": groups,
            "models": models,
        })
        if backend_version is not UNSET:
            field_dict["backend_version"] = backend_version
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if models_truncated is not UNSET:
            field_dict["models_truncated"] = models_truncated

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_route_group import ModelGatewayRouteGroup
        d = dict(src_dict)
        source = ModelGatewayBackendReportSource(d.pop("source"))




        observed_at = isoparse(d.pop("observed_at"))




        groups = []
        _groups = d.pop("groups")
        for groups_item_data in (_groups):
            groups_item = ModelGatewayRouteGroup.from_dict(groups_item_data)



            groups.append(groups_item)


        models = cast(list[str], d.pop("models"))


        backend_version = d.pop("backend_version", UNSET)

        warnings = []
        _warnings = d.pop("warnings", UNSET)
        for warnings_item_data in (_warnings or []):
            warnings_item = ModelGatewayBackendReportWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        models_truncated = d.pop("models_truncated", UNSET)

        model_gateway_backend_routes = cls(
            source=source,
            observed_at=observed_at,
            groups=groups,
            models=models,
            backend_version=backend_version,
            warnings=warnings,
            models_truncated=models_truncated,
        )


        model_gateway_backend_routes.additional_properties = d
        return model_gateway_backend_routes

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
