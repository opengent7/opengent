from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="PlatformOverviewCounts")



@_attrs_define
class PlatformOverviewCounts:
    """ 
        Attributes:
            tenants_total (int):
            tenants_active (int):
            tenants_suspended (int):
            tenants_deleting (int):
            signup_requests_pending (int):
            projects_total (int):
            projects_active (int):
            users_total (int):
            users_active (int):
     """

    tenants_total: int
    tenants_active: int
    tenants_suspended: int
    tenants_deleting: int
    signup_requests_pending: int
    projects_total: int
    projects_active: int
    users_total: int
    users_active: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        tenants_total = self.tenants_total

        tenants_active = self.tenants_active

        tenants_suspended = self.tenants_suspended

        tenants_deleting = self.tenants_deleting

        signup_requests_pending = self.signup_requests_pending

        projects_total = self.projects_total

        projects_active = self.projects_active

        users_total = self.users_total

        users_active = self.users_active


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "tenants_total": tenants_total,
            "tenants_active": tenants_active,
            "tenants_suspended": tenants_suspended,
            "tenants_deleting": tenants_deleting,
            "signup_requests_pending": signup_requests_pending,
            "projects_total": projects_total,
            "projects_active": projects_active,
            "users_total": users_total,
            "users_active": users_active,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        tenants_total = d.pop("tenants_total")

        tenants_active = d.pop("tenants_active")

        tenants_suspended = d.pop("tenants_suspended")

        tenants_deleting = d.pop("tenants_deleting")

        signup_requests_pending = d.pop("signup_requests_pending")

        projects_total = d.pop("projects_total")

        projects_active = d.pop("projects_active")

        users_total = d.pop("users_total")

        users_active = d.pop("users_active")

        platform_overview_counts = cls(
            tenants_total=tenants_total,
            tenants_active=tenants_active,
            tenants_suspended=tenants_suspended,
            tenants_deleting=tenants_deleting,
            signup_requests_pending=signup_requests_pending,
            projects_total=projects_total,
            projects_active=projects_active,
            users_total=users_total,
            users_active=users_active,
        )


        platform_overview_counts.additional_properties = d
        return platform_overview_counts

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
