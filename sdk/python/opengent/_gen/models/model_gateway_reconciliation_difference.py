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

from ..models.model_gateway_reconciliation_difference_kind import (
  ModelGatewayReconciliationDifferenceKind,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_reconciliation_figures import (
    ModelGatewayReconciliationFigures,
  )





T = TypeVar("T", bound="ModelGatewayReconciliationDifference")



@_attrs_define
class ModelGatewayReconciliationDifference:
    """ 
        Attributes:
            kind (ModelGatewayReconciliationDifferenceKind):
            backend_request_id (str): 后端的请求 ID（OpenGent 尝试记录的 `backend_trace_id`）
            at (datetime.datetime): OpenGent 尝试的开始时间，或后端记录的时间（`missing_in_opengent`）
            request_id (Union[Unset, str]): OpenGent 的请求 ID（`missing_in_opengent` 时省略）
            attempt_id (Union[Unset, str]): OpenGent 的尝试 ID（`missing_in_opengent` 时省略）
            model (Union[Unset, str]): OpenGent 请求的模型（路由组的模型名），或后端记录的模型
            ledger (Union[Unset, ModelGatewayReconciliationFigures]): 一边的数字：OpenGent 的 Token 与目录估算费用（美元），或后端上报的
                Token、标准费用（美元，Sub2API）与实际扣除（后端单位）。未知的省略。
            backend (Union[Unset, ModelGatewayReconciliationFigures]): 一边的数字：OpenGent 的 Token 与目录估算费用（美元），或后端上报的
                Token、标准费用（美元，Sub2API）与实际扣除（后端单位）。未知的省略。
     """

    kind: ModelGatewayReconciliationDifferenceKind
    backend_request_id: str
    at: datetime.datetime
    request_id: Union[Unset, str] = UNSET
    attempt_id: Union[Unset, str] = UNSET
    model: Union[Unset, str] = UNSET
    ledger: Union[Unset, 'ModelGatewayReconciliationFigures'] = UNSET
    backend: Union[Unset, 'ModelGatewayReconciliationFigures'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_reconciliation_figures import (
          ModelGatewayReconciliationFigures,
        )
        kind = self.kind.value

        backend_request_id = self.backend_request_id

        at = self.at.isoformat()

        request_id = self.request_id

        attempt_id = self.attempt_id

        model = self.model

        ledger: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.ledger, Unset):
            ledger = self.ledger.to_dict()

        backend: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.backend, Unset):
            backend = self.backend.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "kind": kind,
            "backend_request_id": backend_request_id,
            "at": at,
        })
        if request_id is not UNSET:
            field_dict["request_id"] = request_id
        if attempt_id is not UNSET:
            field_dict["attempt_id"] = attempt_id
        if model is not UNSET:
            field_dict["model"] = model
        if ledger is not UNSET:
            field_dict["ledger"] = ledger
        if backend is not UNSET:
            field_dict["backend"] = backend

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_reconciliation_figures import (
          ModelGatewayReconciliationFigures,
        )
        d = dict(src_dict)
        kind = ModelGatewayReconciliationDifferenceKind(d.pop("kind"))




        backend_request_id = d.pop("backend_request_id")

        at = isoparse(d.pop("at"))




        request_id = d.pop("request_id", UNSET)

        attempt_id = d.pop("attempt_id", UNSET)

        model = d.pop("model", UNSET)

        _ledger = d.pop("ledger", UNSET)
        ledger: Union[Unset, ModelGatewayReconciliationFigures]
        if isinstance(_ledger,  Unset):
            ledger = UNSET
        else:
            ledger = ModelGatewayReconciliationFigures.from_dict(_ledger)




        _backend = d.pop("backend", UNSET)
        backend: Union[Unset, ModelGatewayReconciliationFigures]
        if isinstance(_backend,  Unset):
            backend = UNSET
        else:
            backend = ModelGatewayReconciliationFigures.from_dict(_backend)




        model_gateway_reconciliation_difference = cls(
            kind=kind,
            backend_request_id=backend_request_id,
            at=at,
            request_id=request_id,
            attempt_id=attempt_id,
            model=model,
            ledger=ledger,
            backend=backend,
        )


        model_gateway_reconciliation_difference.additional_properties = d
        return model_gateway_reconciliation_difference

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
