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

from ..models.sandbox_template_status import SandboxTemplateStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxTemplate")



@_attrs_define
class SandboxTemplate:
    """ 
        Attributes:
            name (str):
            image (str):
            cpu_count (int):
            memory_mb (int):
            status (SandboxTemplateStatus):
            error (str): 构建失败的原因（平台返回）
            updated_at (datetime.datetime):
     """

    name: str
    image: str
    cpu_count: int
    memory_mb: int
    status: SandboxTemplateStatus
    error: str
    updated_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        image = self.image

        cpu_count = self.cpu_count

        memory_mb = self.memory_mb

        status = self.status.value

        error = self.error

        updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "image": image,
            "cpu_count": cpu_count,
            "memory_mb": memory_mb,
            "status": status,
            "error": error,
            "updated_at": updated_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name")

        image = d.pop("image")

        cpu_count = d.pop("cpu_count")

        memory_mb = d.pop("memory_mb")

        status = SandboxTemplateStatus(d.pop("status"))




        error = d.pop("error")

        updated_at = isoparse(d.pop("updated_at"))




        sandbox_template = cls(
            name=name,
            image=image,
            cpu_count=cpu_count,
            memory_mb=memory_mb,
            status=status,
            error=error,
            updated_at=updated_at,
        )


        sandbox_template.additional_properties = d
        return sandbox_template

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
