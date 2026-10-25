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
from ..models.model_gateway_reconciliation_report_notes_item import (
  ModelGatewayReconciliationReportNotesItem,
)
from ..models.model_gateway_reconciliation_report_reconcile_scope import (
  ModelGatewayReconciliationReportReconcileScope,
)
from ..models.model_gateway_reconciliation_report_unit import (
  ModelGatewayReconciliationReportUnit,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_reconciliation_counts import (
    ModelGatewayReconciliationCounts,
  )
  from ..models.model_gateway_reconciliation_difference import (
    ModelGatewayReconciliationDifference,
  )





T = TypeVar("T", bound="ModelGatewayReconciliationReport")



@_attrs_define
class ModelGatewayReconciliationReport:
    """ 
        Attributes:
            source (ModelGatewayBackendReportSource):
            observed_at (datetime.datetime): Gateway 读取的时间（实时读取，不缓存）
            unit (ModelGatewayReconciliationReportUnit): 后端金额的单位（New API 额度点数、Sub2API 美元）
            compared_since (datetime.datetime): 参与比较的起点（读取截断时晚于范围的起点）
            compared_until (datetime.datetime): 参与比较的终点（范围的终点，或读取时刻之前 2 分钟：更晚开始的尝试可能还没有写入后端）
            cost_compared (bool): 是否比较了费用（后端单位为美元时；New API 连接打开 `reconcile_quota_per_unit` 且后端报告了 QuotaPerUnit 时按换算后的美元比较）
            ledger_truncated (bool):
            backend_truncated (bool):
            counts (ModelGatewayReconciliationCounts):
            differences (list['ModelGatewayReconciliationDifference']):
            differences_truncated (bool):
            backend_version (Union[Unset, str]): 后端报告的版本；读不到时省略
            warnings (Union[Unset, list[ModelGatewayBackendReportWarningsItem]]):
            reconcile_scope (Union[Unset, ModelGatewayReconciliationReportReconcileScope]): 读取的后端记录范围（New API 连接的
                `reconcile_scope`）；其他后端省略
            quota_per_unit (Union[Unset, str]): 换算费用所用的后端 QuotaPerUnit（每美元的额度点数）；没有换算时省略。换算后的金额在差异的 `backend.cost`
                中，`actual_cost` 仍是额度点数
            notes (Union[Unset, list[ModelGatewayReconciliationReportNotesItem]]): 报告的说明：`quota_per_unit_unavailable`（连接要求按
                QuotaPerUnit 比较费用，但后端没有报告可用的值，本次没有比较费用）、
                `rotated_tokens_missing`（只读当前推理令牌的记录：托管轮换前旧令牌的请求显示为后端缺失）。
     """

    source: ModelGatewayBackendReportSource
    observed_at: datetime.datetime
    unit: ModelGatewayReconciliationReportUnit
    compared_since: datetime.datetime
    compared_until: datetime.datetime
    cost_compared: bool
    ledger_truncated: bool
    backend_truncated: bool
    counts: 'ModelGatewayReconciliationCounts'
    differences: list['ModelGatewayReconciliationDifference']
    differences_truncated: bool
    backend_version: Union[Unset, str] = UNSET
    warnings: Union[Unset, list[ModelGatewayBackendReportWarningsItem]] = UNSET
    reconcile_scope: Union[Unset, ModelGatewayReconciliationReportReconcileScope] = UNSET
    quota_per_unit: Union[Unset, str] = UNSET
    notes: Union[Unset, list[ModelGatewayReconciliationReportNotesItem]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_reconciliation_counts import (
          ModelGatewayReconciliationCounts,
        )
        from ..models.model_gateway_reconciliation_difference import (
          ModelGatewayReconciliationDifference,
        )
        source = self.source.value

        observed_at = self.observed_at.isoformat()

        unit = self.unit.value

        compared_since = self.compared_since.isoformat()

        compared_until = self.compared_until.isoformat()

        cost_compared = self.cost_compared

        ledger_truncated = self.ledger_truncated

        backend_truncated = self.backend_truncated

        counts = self.counts.to_dict()

        differences = []
        for differences_item_data in self.differences:
            differences_item = differences_item_data.to_dict()
            differences.append(differences_item)



        differences_truncated = self.differences_truncated

        backend_version = self.backend_version

        warnings: Union[Unset, list[str]] = UNSET
        if not isinstance(self.warnings, Unset):
            warnings = []
            for warnings_item_data in self.warnings:
                warnings_item = warnings_item_data.value
                warnings.append(warnings_item)



        reconcile_scope: Union[Unset, str] = UNSET
        if not isinstance(self.reconcile_scope, Unset):
            reconcile_scope = self.reconcile_scope.value


        quota_per_unit = self.quota_per_unit

        notes: Union[Unset, list[str]] = UNSET
        if not isinstance(self.notes, Unset):
            notes = []
            for notes_item_data in self.notes:
                notes_item = notes_item_data.value
                notes.append(notes_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "source": source,
            "observed_at": observed_at,
            "unit": unit,
            "compared_since": compared_since,
            "compared_until": compared_until,
            "cost_compared": cost_compared,
            "ledger_truncated": ledger_truncated,
            "backend_truncated": backend_truncated,
            "counts": counts,
            "differences": differences,
            "differences_truncated": differences_truncated,
        })
        if backend_version is not UNSET:
            field_dict["backend_version"] = backend_version
        if warnings is not UNSET:
            field_dict["warnings"] = warnings
        if reconcile_scope is not UNSET:
            field_dict["reconcile_scope"] = reconcile_scope
        if quota_per_unit is not UNSET:
            field_dict["quota_per_unit"] = quota_per_unit
        if notes is not UNSET:
            field_dict["notes"] = notes

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_reconciliation_counts import (
          ModelGatewayReconciliationCounts,
        )
        from ..models.model_gateway_reconciliation_difference import (
          ModelGatewayReconciliationDifference,
        )
        d = dict(src_dict)
        source = ModelGatewayBackendReportSource(d.pop("source"))




        observed_at = isoparse(d.pop("observed_at"))




        unit = ModelGatewayReconciliationReportUnit(d.pop("unit"))




        compared_since = isoparse(d.pop("compared_since"))




        compared_until = isoparse(d.pop("compared_until"))




        cost_compared = d.pop("cost_compared")

        ledger_truncated = d.pop("ledger_truncated")

        backend_truncated = d.pop("backend_truncated")

        counts = ModelGatewayReconciliationCounts.from_dict(d.pop("counts"))




        differences = []
        _differences = d.pop("differences")
        for differences_item_data in (_differences):
            differences_item = ModelGatewayReconciliationDifference.from_dict(differences_item_data)



            differences.append(differences_item)


        differences_truncated = d.pop("differences_truncated")

        backend_version = d.pop("backend_version", UNSET)

        warnings = []
        _warnings = d.pop("warnings", UNSET)
        for warnings_item_data in (_warnings or []):
            warnings_item = ModelGatewayBackendReportWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        _reconcile_scope = d.pop("reconcile_scope", UNSET)
        reconcile_scope: Union[Unset, ModelGatewayReconciliationReportReconcileScope]
        if isinstance(_reconcile_scope,  Unset):
            reconcile_scope = UNSET
        else:
            reconcile_scope = ModelGatewayReconciliationReportReconcileScope(_reconcile_scope)




        quota_per_unit = d.pop("quota_per_unit", UNSET)

        notes = []
        _notes = d.pop("notes", UNSET)
        for notes_item_data in (_notes or []):
            notes_item = ModelGatewayReconciliationReportNotesItem(notes_item_data)



            notes.append(notes_item)


        model_gateway_reconciliation_report = cls(
            source=source,
            observed_at=observed_at,
            unit=unit,
            compared_since=compared_since,
            compared_until=compared_until,
            cost_compared=cost_compared,
            ledger_truncated=ledger_truncated,
            backend_truncated=backend_truncated,
            counts=counts,
            differences=differences,
            differences_truncated=differences_truncated,
            backend_version=backend_version,
            warnings=warnings,
            reconcile_scope=reconcile_scope,
            quota_per_unit=quota_per_unit,
            notes=notes,
        )


        model_gateway_reconciliation_report.additional_properties = d
        return model_gateway_reconciliation_report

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
