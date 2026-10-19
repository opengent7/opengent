from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.capability_egress_status import CapabilityEgressStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="CapabilityEgress")



@_attrs_define
class CapabilityEgress:
    """ 
        Attributes:
            domain (str):
            port (int):
            status (CapabilityEgressStatus):
            request_id (str): `pending` 时为等待审批的放行申请
     """

    domain: str
    port: int
    status: CapabilityEgressStatus
    request_id: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        domain = self.domain

        port = self.port

        status = self.status.value

        request_id = self.request_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "domain": domain,
            "port": port,
            "status": status,
            "request_id": request_id,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        domain = d.pop("domain")

        port = d.pop("port")

        status = CapabilityEgressStatus(d.pop("status"))




        request_id = d.pop("request_id")

        capability_egress = cls(
            domain=domain,
            port=port,
            status=status,
            request_id=request_id,
        )


        capability_egress.additional_properties = d
        return capability_egress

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
