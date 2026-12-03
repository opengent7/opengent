from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="PlatformOverviewTargets")



@_attrs_define
class PlatformOverviewTargets:
    """ 
        Attributes:
            tenant_targets_total (int):
            tenant_targets_ready (int):
            tenant_nodes_total (int):
            tenant_nodes_ready (int):
            pool_targets_total (int):
            pool_targets_ready (int):
            pool_nodes_total (int):
            pool_nodes_ready (int):
     """

    tenant_targets_total: int
    tenant_targets_ready: int
    tenant_nodes_total: int
    tenant_nodes_ready: int
    pool_targets_total: int
    pool_targets_ready: int
    pool_nodes_total: int
    pool_nodes_ready: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        tenant_targets_total = self.tenant_targets_total

        tenant_targets_ready = self.tenant_targets_ready

        tenant_nodes_total = self.tenant_nodes_total

        tenant_nodes_ready = self.tenant_nodes_ready

        pool_targets_total = self.pool_targets_total

        pool_targets_ready = self.pool_targets_ready

        pool_nodes_total = self.pool_nodes_total

        pool_nodes_ready = self.pool_nodes_ready


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "tenant_targets_total": tenant_targets_total,
            "tenant_targets_ready": tenant_targets_ready,
            "tenant_nodes_total": tenant_nodes_total,
            "tenant_nodes_ready": tenant_nodes_ready,
            "pool_targets_total": pool_targets_total,
            "pool_targets_ready": pool_targets_ready,
            "pool_nodes_total": pool_nodes_total,
            "pool_nodes_ready": pool_nodes_ready,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        tenant_targets_total = d.pop("tenant_targets_total")

        tenant_targets_ready = d.pop("tenant_targets_ready")

        tenant_nodes_total = d.pop("tenant_nodes_total")

        tenant_nodes_ready = d.pop("tenant_nodes_ready")

        pool_targets_total = d.pop("pool_targets_total")

        pool_targets_ready = d.pop("pool_targets_ready")

        pool_nodes_total = d.pop("pool_nodes_total")

        pool_nodes_ready = d.pop("pool_nodes_ready")

        platform_overview_targets = cls(
            tenant_targets_total=tenant_targets_total,
            tenant_targets_ready=tenant_targets_ready,
            tenant_nodes_total=tenant_nodes_total,
            tenant_nodes_ready=tenant_nodes_ready,
            pool_targets_total=pool_targets_total,
            pool_targets_ready=pool_targets_ready,
            pool_nodes_total=pool_nodes_total,
            pool_nodes_ready=pool_nodes_ready,
        )


        platform_overview_targets.additional_properties = d
        return platform_overview_targets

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
