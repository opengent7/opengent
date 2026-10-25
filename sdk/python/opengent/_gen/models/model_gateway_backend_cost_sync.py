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

from ..models.model_gateway_backend_cost_sync_unit import (
    ModelGatewayBackendCostSyncUnit,
)
from ..models.model_gateway_management_error_class import (
    ModelGatewayManagementErrorClass,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayBackendCostSync")



@_attrs_define
class ModelGatewayBackendCostSync:
    """ 
        Attributes:
            ok (bool):
            checked_at (datetime.datetime):
            from_ (datetime.date):
            to (datetime.date):
            backend_records (int): 读到的后端记录数（范围内，按后端请求 ID 去重）
            recorded (int): 对上本租户这个连接的尝试并写入（或更新）的后端费用数
            unmatched (int): 没有对上尝试的后端记录数（不记录）
            backend_truncated (bool): 后端记录多于读取上限（1000 条），只同步了最近的部分
            error_class (Union[Unset, ModelGatewayManagementErrorClass]):
                管理读取失败的分类（只有类别）：连接测试的分类之外，`management_not_configured` 需要管理凭据而连接没有、`management_forbidden` 后端拒绝
                凭据（之后同一凭据熔断，直到凭据被更新）、`isolation_required` 需要 self / dedicated 级别而连接不满足隔离条件、`backend_precondition`
                后端前置条件未满足（如 Sub2API 合规确认）。
            unit (Union[Unset, ModelGatewayBackendCostSyncUnit]): 后端金额的单位（读取成功时）
     """

    ok: bool
    checked_at: datetime.datetime
    from_: datetime.date
    to: datetime.date
    backend_records: int
    recorded: int
    unmatched: int
    backend_truncated: bool
    error_class: Union[Unset, ModelGatewayManagementErrorClass] = UNSET
    unit: Union[Unset, ModelGatewayBackendCostSyncUnit] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        checked_at = self.checked_at.isoformat()

        from_ = self.from_.isoformat()

        to = self.to.isoformat()

        backend_records = self.backend_records

        recorded = self.recorded

        unmatched = self.unmatched

        backend_truncated = self.backend_truncated

        error_class: Union[Unset, str] = UNSET
        if not isinstance(self.error_class, Unset):
            error_class = self.error_class.value


        unit: Union[Unset, str] = UNSET
        if not isinstance(self.unit, Unset):
            unit = self.unit.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "checked_at": checked_at,
            "from": from_,
            "to": to,
            "backend_records": backend_records,
            "recorded": recorded,
            "unmatched": unmatched,
            "backend_truncated": backend_truncated,
        })
        if error_class is not UNSET:
            field_dict["error_class"] = error_class
        if unit is not UNSET:
            field_dict["unit"] = unit

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ok = d.pop("ok")

        checked_at = isoparse(d.pop("checked_at"))




        from_ = isoparse(d.pop("from")).date()




        to = isoparse(d.pop("to")).date()




        backend_records = d.pop("backend_records")

        recorded = d.pop("recorded")

        unmatched = d.pop("unmatched")

        backend_truncated = d.pop("backend_truncated")

        _error_class = d.pop("error_class", UNSET)
        error_class: Union[Unset, ModelGatewayManagementErrorClass]
        if isinstance(_error_class,  Unset):
            error_class = UNSET
        else:
            error_class = ModelGatewayManagementErrorClass(_error_class)




        _unit = d.pop("unit", UNSET)
        unit: Union[Unset, ModelGatewayBackendCostSyncUnit]
        if isinstance(_unit,  Unset):
            unit = UNSET
        else:
            unit = ModelGatewayBackendCostSyncUnit(_unit)




        model_gateway_backend_cost_sync = cls(
            ok=ok,
            checked_at=checked_at,
            from_=from_,
            to=to,
            backend_records=backend_records,
            recorded=recorded,
            unmatched=unmatched,
            backend_truncated=backend_truncated,
            error_class=error_class,
            unit=unit,
        )


        model_gateway_backend_cost_sync.additional_properties = d
        return model_gateway_backend_cost_sync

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
