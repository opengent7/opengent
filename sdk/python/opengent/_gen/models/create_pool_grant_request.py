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

from ..types import UNSET, Unset

T = TypeVar("T", bound="CreatePoolGrantRequest")



@_attrs_define
class CreatePoolGrantRequest:
    """ 
        Attributes:
            target_id (str):
            tenant_id (Union[Unset, str]):
            plan_id (Union[Unset, str]):
     """

    target_id: str
    tenant_id: Union[Unset, str] = UNSET
    plan_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        target_id = self.target_id

        tenant_id = self.tenant_id

        plan_id = self.plan_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "target_id": target_id,
        })
        if tenant_id is not UNSET:
            field_dict["tenant_id"] = tenant_id
        if plan_id is not UNSET:
            field_dict["plan_id"] = plan_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        target_id = d.pop("target_id")

        tenant_id = d.pop("tenant_id", UNSET)

        plan_id = d.pop("plan_id", UNSET)

        create_pool_grant_request = cls(
            target_id=target_id,
            tenant_id=tenant_id,
            plan_id=plan_id,
        )


        create_pool_grant_request.additional_properties = d
        return create_pool_grant_request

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
