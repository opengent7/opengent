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
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.instance_session_revocation_status import InstanceSessionRevocationStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="InstanceSessionRevocation")



@_attrs_define
class InstanceSessionRevocation:
    """ 
        Attributes:
            status (InstanceSessionRevocationStatus): `revoked`：已在运行中的实例内吊销；`pending`：实例未运行，下一次启动前吊销
            revoked_count (Union[Unset, int]): 吊销的会话数（`status=revoked` 时）
     """

    status: InstanceSessionRevocationStatus
    revoked_count: Union[Unset, int] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        status = self.status.value

        revoked_count = self.revoked_count


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "status": status,
        })
        if revoked_count is not UNSET:
            field_dict["revoked_count"] = revoked_count

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        status = InstanceSessionRevocationStatus(d.pop("status"))




        revoked_count = d.pop("revoked_count", UNSET)

        instance_session_revocation = cls(
            status=status,
            revoked_count=revoked_count,
        )


        instance_session_revocation.additional_properties = d
        return instance_session_revocation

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
