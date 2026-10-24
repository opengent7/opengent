from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayReconciliationCounts")



@_attrs_define
class ModelGatewayReconciliationCounts:
    """ 
        Attributes:
            ledger_attempts (int): 范围内读到的 OpenGent 尝试数
            backend_records (int): 范围内读到的后端记录数
            matched (int):
            token_mismatch (int):
            cost_mismatch (int):
            missing_on_backend (int):
            missing_in_opengent (int):
            untraced (int): 没有后端请求 ID 的尝试（无法逐条比对）
            not_billed (int): 后端没有记录的失败 / 中止 / 未知尝试（后端只记录计费的请求，属于预期）
            not_compared (int): 因截断、范围之外开始或刚刚开始而没有参与比较的记录
     """

    ledger_attempts: int
    backend_records: int
    matched: int
    token_mismatch: int
    cost_mismatch: int
    missing_on_backend: int
    missing_in_opengent: int
    untraced: int
    not_billed: int
    not_compared: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        ledger_attempts = self.ledger_attempts

        backend_records = self.backend_records

        matched = self.matched

        token_mismatch = self.token_mismatch

        cost_mismatch = self.cost_mismatch

        missing_on_backend = self.missing_on_backend

        missing_in_opengent = self.missing_in_opengent

        untraced = self.untraced

        not_billed = self.not_billed

        not_compared = self.not_compared


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ledger_attempts": ledger_attempts,
            "backend_records": backend_records,
            "matched": matched,
            "token_mismatch": token_mismatch,
            "cost_mismatch": cost_mismatch,
            "missing_on_backend": missing_on_backend,
            "missing_in_opengent": missing_in_opengent,
            "untraced": untraced,
            "not_billed": not_billed,
            "not_compared": not_compared,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ledger_attempts = d.pop("ledger_attempts")

        backend_records = d.pop("backend_records")

        matched = d.pop("matched")

        token_mismatch = d.pop("token_mismatch")

        cost_mismatch = d.pop("cost_mismatch")

        missing_on_backend = d.pop("missing_on_backend")

        missing_in_opengent = d.pop("missing_in_opengent")

        untraced = d.pop("untraced")

        not_billed = d.pop("not_billed")

        not_compared = d.pop("not_compared")

        model_gateway_reconciliation_counts = cls(
            ledger_attempts=ledger_attempts,
            backend_records=backend_records,
            matched=matched,
            token_mismatch=token_mismatch,
            cost_mismatch=cost_mismatch,
            missing_on_backend=missing_on_backend,
            missing_in_opengent=missing_in_opengent,
            untraced=untraced,
            not_billed=not_billed,
            not_compared=not_compared,
        )


        model_gateway_reconciliation_counts.additional_properties = d
        return model_gateway_reconciliation_counts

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
