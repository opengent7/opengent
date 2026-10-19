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

T = TypeVar("T", bound="SandboxCheck")



@_attrs_define
class SandboxCheck:
    """ 
        Attributes:
            ok (bool):
            reachable (bool):
            authorized (bool):
            checked_at (datetime.datetime):
            error (Union[Unset, str]):
     """

    ok: bool
    reachable: bool
    authorized: bool
    checked_at: datetime.datetime
    error: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        reachable = self.reachable

        authorized = self.authorized

        checked_at = self.checked_at.isoformat()

        error = self.error


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "reachable": reachable,
            "authorized": authorized,
            "checked_at": checked_at,
        })
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ok = d.pop("ok")

        reachable = d.pop("reachable")

        authorized = d.pop("authorized")

        checked_at = isoparse(d.pop("checked_at"))




        error = d.pop("error", UNSET)

        sandbox_check = cls(
            ok=ok,
            reachable=reachable,
            authorized=authorized,
            checked_at=checked_at,
            error=error,
        )


        sandbox_check.additional_properties = d
        return sandbox_check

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
