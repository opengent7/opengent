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

from ..models.runtime_verification_status import RuntimeVerificationStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.runtime_verification_report import RuntimeVerificationReport





T = TypeVar("T", bound="RuntimeVerification")



@_attrs_define
class RuntimeVerification:
    """ 
        Attributes:
            id (str):
            runtime_version_id (str):
            status (RuntimeVerificationStatus):
            tenant_id (str):
            report (RuntimeVerificationReport):
            error (str):
            created_by (str):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            instance_id (Union[Unset, str]):
            finished_at (Union[Unset, datetime.datetime]):
     """

    id: str
    runtime_version_id: str
    status: RuntimeVerificationStatus
    tenant_id: str
    report: 'RuntimeVerificationReport'
    error: str
    created_by: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    instance_id: Union[Unset, str] = UNSET
    finished_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.runtime_verification_report import RuntimeVerificationReport
        id = self.id

        runtime_version_id = self.runtime_version_id

        status = self.status.value

        tenant_id = self.tenant_id

        report = self.report.to_dict()

        error = self.error

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        instance_id = self.instance_id

        finished_at: Union[Unset, str] = UNSET
        if not isinstance(self.finished_at, Unset):
            finished_at = self.finished_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "runtime_version_id": runtime_version_id,
            "status": status,
            "tenant_id": tenant_id,
            "report": report,
            "error": error,
            "created_by": created_by,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if instance_id is not UNSET:
            field_dict["instance_id"] = instance_id
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.runtime_verification_report import RuntimeVerificationReport
        d = dict(src_dict)
        id = d.pop("id")

        runtime_version_id = d.pop("runtime_version_id")

        status = RuntimeVerificationStatus(d.pop("status"))




        tenant_id = d.pop("tenant_id")

        report = RuntimeVerificationReport.from_dict(d.pop("report"))




        error = d.pop("error")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        instance_id = d.pop("instance_id", UNSET)

        _finished_at = d.pop("finished_at", UNSET)
        finished_at: Union[Unset, datetime.datetime]
        if isinstance(_finished_at,  Unset):
            finished_at = UNSET
        else:
            finished_at = isoparse(_finished_at)




        runtime_verification = cls(
            id=id,
            runtime_version_id=runtime_version_id,
            status=status,
            tenant_id=tenant_id,
            report=report,
            error=error,
            created_by=created_by,
            created_at=created_at,
            updated_at=updated_at,
            instance_id=instance_id,
            finished_at=finished_at,
        )


        runtime_verification.additional_properties = d
        return runtime_verification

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
