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
  from ..models.model_protocol_probe_row import ModelProtocolProbeRow
  from ..models.protocol_probe_result import ProtocolProbeResult





T = TypeVar("T", bound="DetectModelGatewayProtocolsResponse")



@_attrs_define
class DetectModelGatewayProtocolsResponse:
    """ 
        Attributes:
            results (list['ProtocolProbeResult']):
            checked_at (datetime.datetime):
            model_matrix (Union[Unset, list['ModelProtocolProbeRow']]):
     """

    results: list['ProtocolProbeResult']
    checked_at: datetime.datetime
    model_matrix: Union[Unset, list['ModelProtocolProbeRow']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_protocol_probe_row import ModelProtocolProbeRow
        from ..models.protocol_probe_result import ProtocolProbeResult
        results = []
        for results_item_data in self.results:
            results_item = results_item_data.to_dict()
            results.append(results_item)



        checked_at = self.checked_at.isoformat()

        model_matrix: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.model_matrix, Unset):
            model_matrix = []
            for model_matrix_item_data in self.model_matrix:
                model_matrix_item = model_matrix_item_data.to_dict()
                model_matrix.append(model_matrix_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "results": results,
            "checked_at": checked_at,
        })
        if model_matrix is not UNSET:
            field_dict["model_matrix"] = model_matrix

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_protocol_probe_row import ModelProtocolProbeRow
        from ..models.protocol_probe_result import ProtocolProbeResult
        d = dict(src_dict)
        results = []
        _results = d.pop("results")
        for results_item_data in (_results):
            results_item = ProtocolProbeResult.from_dict(results_item_data)



            results.append(results_item)


        checked_at = isoparse(d.pop("checked_at"))




        model_matrix = []
        _model_matrix = d.pop("model_matrix", UNSET)
        for model_matrix_item_data in (_model_matrix or []):
            model_matrix_item = ModelProtocolProbeRow.from_dict(model_matrix_item_data)



            model_matrix.append(model_matrix_item)


        detect_model_gateway_protocols_response = cls(
            results=results,
            checked_at=checked_at,
            model_matrix=model_matrix,
        )


        detect_model_gateway_protocols_response.additional_properties = d
        return detect_model_gateway_protocols_response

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
