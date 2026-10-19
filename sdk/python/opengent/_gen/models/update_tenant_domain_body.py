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

T = TypeVar("T", bound="UpdateTenantDomainBody")



@_attrs_define
class UpdateTenantDomainBody:
    """ 
        Attributes:
            auto_join (Union[Unset, bool]):
            require_sso (Union[Unset, bool]):
     """

    auto_join: Union[Unset, bool] = UNSET
    require_sso: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        auto_join = self.auto_join

        require_sso = self.require_sso


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if auto_join is not UNSET:
            field_dict["auto_join"] = auto_join
        if require_sso is not UNSET:
            field_dict["require_sso"] = require_sso

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        auto_join = d.pop("auto_join", UNSET)

        require_sso = d.pop("require_sso", UNSET)

        update_tenant_domain_body = cls(
            auto_join=auto_join,
            require_sso=require_sso,
        )


        update_tenant_domain_body.additional_properties = d
        return update_tenant_domain_body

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
