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

T = TypeVar("T", bound="PoolGrant")



@_attrs_define
class PoolGrant:
    """ 
        Attributes:
            id (str):
            target_id (str):
            target_name (str):
            created_at (datetime.datetime):
            tenant_id (Union[Unset, str]): 分配给的租户（与 plan_id 二选一）
            tenant_name (Union[Unset, str]):
            plan_id (Union[Unset, str]): 分配给的套餐（与 tenant_id 二选一）
            plan_name (Union[Unset, str]):
     """

    id: str
    target_id: str
    target_name: str
    created_at: datetime.datetime
    tenant_id: Union[Unset, str] = UNSET
    tenant_name: Union[Unset, str] = UNSET
    plan_id: Union[Unset, str] = UNSET
    plan_name: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        target_id = self.target_id

        target_name = self.target_name

        created_at = self.created_at.isoformat()

        tenant_id = self.tenant_id

        tenant_name = self.tenant_name

        plan_id = self.plan_id

        plan_name = self.plan_name


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "target_id": target_id,
            "target_name": target_name,
            "created_at": created_at,
        })
        if tenant_id is not UNSET:
            field_dict["tenant_id"] = tenant_id
        if tenant_name is not UNSET:
            field_dict["tenant_name"] = tenant_name
        if plan_id is not UNSET:
            field_dict["plan_id"] = plan_id
        if plan_name is not UNSET:
            field_dict["plan_name"] = plan_name

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        target_id = d.pop("target_id")

        target_name = d.pop("target_name")

        created_at = isoparse(d.pop("created_at"))




        tenant_id = d.pop("tenant_id", UNSET)

        tenant_name = d.pop("tenant_name", UNSET)

        plan_id = d.pop("plan_id", UNSET)

        plan_name = d.pop("plan_name", UNSET)

        pool_grant = cls(
            id=id,
            target_id=target_id,
            target_name=target_name,
            created_at=created_at,
            tenant_id=tenant_id,
            tenant_name=tenant_name,
            plan_id=plan_id,
            plan_name=plan_name,
        )


        pool_grant.additional_properties = d
        return pool_grant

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
