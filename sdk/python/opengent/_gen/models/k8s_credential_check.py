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

T = TypeVar("T", bound="K8SCredentialCheck")



@_attrs_define
class K8SCredentialCheck:
    """ 
        Attributes:
            ok (bool): 集群可达且权限齐全
            reachable (bool):
            missing (list[str]): 缺少的权限，例如 `create daemonsets.apps in opengent-system`
            storage_classes (list[str]):
            runtime_classes (list[str]):
            checked_at (datetime.datetime):
            version (Union[Unset, str]):
            error (Union[Unset, str]):
     """

    ok: bool
    reachable: bool
    missing: list[str]
    storage_classes: list[str]
    runtime_classes: list[str]
    checked_at: datetime.datetime
    version: Union[Unset, str] = UNSET
    error: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        ok = self.ok

        reachable = self.reachable

        missing = self.missing



        storage_classes = self.storage_classes



        runtime_classes = self.runtime_classes



        checked_at = self.checked_at.isoformat()

        version = self.version

        error = self.error


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "reachable": reachable,
            "missing": missing,
            "storage_classes": storage_classes,
            "runtime_classes": runtime_classes,
            "checked_at": checked_at,
        })
        if version is not UNSET:
            field_dict["version"] = version
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        ok = d.pop("ok")

        reachable = d.pop("reachable")

        missing = cast(list[str], d.pop("missing"))


        storage_classes = cast(list[str], d.pop("storage_classes"))


        runtime_classes = cast(list[str], d.pop("runtime_classes"))


        checked_at = isoparse(d.pop("checked_at"))




        version = d.pop("version", UNSET)

        error = d.pop("error", UNSET)

        k8s_credential_check = cls(
            ok=ok,
            reachable=reachable,
            missing=missing,
            storage_classes=storage_classes,
            runtime_classes=runtime_classes,
            checked_at=checked_at,
            version=version,
            error=error,
        )


        k8s_credential_check.additional_properties = d
        return k8s_credential_check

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
