from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.scan_policy_block_severity import ScanPolicyBlockSeverity
from ..types import UNSET, Unset

T = TypeVar("T", bound="ScanPolicy")



@_attrs_define
class ScanPolicy:
    """ 
        Attributes:
            block_severity (ScanPolicyBlockSeverity):
            block_unfixed (bool):
            allow_waiver (bool):
     """

    block_severity: ScanPolicyBlockSeverity
    block_unfixed: bool
    allow_waiver: bool
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        block_severity = self.block_severity.value

        block_unfixed = self.block_unfixed

        allow_waiver = self.allow_waiver


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "block_severity": block_severity,
            "block_unfixed": block_unfixed,
            "allow_waiver": allow_waiver,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        block_severity = ScanPolicyBlockSeverity(d.pop("block_severity"))




        block_unfixed = d.pop("block_unfixed")

        allow_waiver = d.pop("allow_waiver")

        scan_policy = cls(
            block_severity=block_severity,
            block_unfixed=block_unfixed,
            allow_waiver=allow_waiver,
        )


        scan_policy.additional_properties = d
        return scan_policy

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
