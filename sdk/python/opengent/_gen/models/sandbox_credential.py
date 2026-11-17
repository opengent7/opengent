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
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_check import SandboxCheck





T = TypeVar("T", bound="SandboxCredential")



@_attrs_define
class SandboxCredential:
    """ 
        Example:
            {'key_last4': 'cdef', 'check': {'ok': True, 'reachable': True, 'authorized': True, 'checked_at':
                '2026-10-18T08:00:00Z'}, 'updated_at': '2026-10-18T08:00:00Z'}

        Attributes:
            key_last4 (str):
            check (SandboxCheck):
            updated_at (datetime.datetime):
     """

    key_last4: str
    check: 'SandboxCheck'
    updated_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_check import SandboxCheck
        key_last4 = self.key_last4

        check = self.check.to_dict()

        updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "key_last4": key_last4,
            "check": check,
            "updated_at": updated_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_check import SandboxCheck
        d = dict(src_dict)
        key_last4 = d.pop("key_last4")

        check = SandboxCheck.from_dict(d.pop("check"))




        updated_at = isoparse(d.pop("updated_at"))




        sandbox_credential = cls(
            key_last4=key_last4,
            check=check,
            updated_at=updated_at,
        )


        sandbox_credential.additional_properties = d
        return sandbox_credential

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
