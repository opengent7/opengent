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

from ..models.model_route_member_health_disabled_reason import (
  ModelRouteMemberHealthDisabledReason,
)
from ..models.model_route_member_health_protocol import ModelRouteMemberHealthProtocol
from ..models.model_route_member_health_provider_kind import (
  ModelRouteMemberHealthProviderKind,
)
from ..models.model_route_member_health_provider_status import (
  ModelRouteMemberHealthProviderStatus,
)
from ..models.model_route_member_health_status import ModelRouteMemberHealthStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_route_account_health import ModelRouteAccountHealth





T = TypeVar("T", bound="ModelRouteMemberHealth")



@_attrs_define
class ModelRouteMemberHealth:
    """ 已发布路由组单个成员的汇总健康状态与账户明细（D-125）。

        Attributes:
            member_index (int):
            provider_id (str):
            provider_name (str):
            provider_kind (ModelRouteMemberHealthProviderKind):
            provider_status (ModelRouteMemberHealthProviderStatus):
            backend_model (str):
            protocol (ModelRouteMemberHealthProtocol):
            priority (int):
            weight (int):
            enabled (bool):
            status (ModelRouteMemberHealthStatus):
            accounts (list['ModelRouteAccountHealth']):
            member_id (Union[Unset, str]):
            disabled_reason (Union[Unset, ModelRouteMemberHealthDisabledReason]):
            drain_active (Union[Unset, bool]):
            ttft_ms (Union[Unset, int]):
            tps (Union[Unset, float]):
            active_cooldown_until (Union[Unset, datetime.datetime]):
     """

    member_index: int
    provider_id: str
    provider_name: str
    provider_kind: ModelRouteMemberHealthProviderKind
    provider_status: ModelRouteMemberHealthProviderStatus
    backend_model: str
    protocol: ModelRouteMemberHealthProtocol
    priority: int
    weight: int
    enabled: bool
    status: ModelRouteMemberHealthStatus
    accounts: list['ModelRouteAccountHealth']
    member_id: Union[Unset, str] = UNSET
    disabled_reason: Union[Unset, ModelRouteMemberHealthDisabledReason] = UNSET
    drain_active: Union[Unset, bool] = UNSET
    ttft_ms: Union[Unset, int] = UNSET
    tps: Union[Unset, float] = UNSET
    active_cooldown_until: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_route_account_health import ModelRouteAccountHealth
        member_index = self.member_index

        provider_id = self.provider_id

        provider_name = self.provider_name

        provider_kind = self.provider_kind.value

        provider_status = self.provider_status.value

        backend_model = self.backend_model

        protocol = self.protocol.value

        priority = self.priority

        weight = self.weight

        enabled = self.enabled

        status = self.status.value

        accounts = []
        for accounts_item_data in self.accounts:
            accounts_item = accounts_item_data.to_dict()
            accounts.append(accounts_item)



        member_id = self.member_id

        disabled_reason: Union[Unset, str] = UNSET
        if not isinstance(self.disabled_reason, Unset):
            disabled_reason = self.disabled_reason.value


        drain_active = self.drain_active

        ttft_ms = self.ttft_ms

        tps = self.tps

        active_cooldown_until: Union[Unset, str] = UNSET
        if not isinstance(self.active_cooldown_until, Unset):
            active_cooldown_until = self.active_cooldown_until.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "member_index": member_index,
            "provider_id": provider_id,
            "provider_name": provider_name,
            "provider_kind": provider_kind,
            "provider_status": provider_status,
            "backend_model": backend_model,
            "protocol": protocol,
            "priority": priority,
            "weight": weight,
            "enabled": enabled,
            "status": status,
            "accounts": accounts,
        })
        if member_id is not UNSET:
            field_dict["member_id"] = member_id
        if disabled_reason is not UNSET:
            field_dict["disabled_reason"] = disabled_reason
        if drain_active is not UNSET:
            field_dict["drain_active"] = drain_active
        if ttft_ms is not UNSET:
            field_dict["ttft_ms"] = ttft_ms
        if tps is not UNSET:
            field_dict["tps"] = tps
        if active_cooldown_until is not UNSET:
            field_dict["active_cooldown_until"] = active_cooldown_until

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_route_account_health import ModelRouteAccountHealth
        d = dict(src_dict)
        member_index = d.pop("member_index")

        provider_id = d.pop("provider_id")

        provider_name = d.pop("provider_name")

        provider_kind = ModelRouteMemberHealthProviderKind(d.pop("provider_kind"))




        provider_status = ModelRouteMemberHealthProviderStatus(d.pop("provider_status"))




        backend_model = d.pop("backend_model")

        protocol = ModelRouteMemberHealthProtocol(d.pop("protocol"))




        priority = d.pop("priority")

        weight = d.pop("weight")

        enabled = d.pop("enabled")

        status = ModelRouteMemberHealthStatus(d.pop("status"))




        accounts = []
        _accounts = d.pop("accounts")
        for accounts_item_data in (_accounts):
            accounts_item = ModelRouteAccountHealth.from_dict(accounts_item_data)



            accounts.append(accounts_item)


        member_id = d.pop("member_id", UNSET)

        _disabled_reason = d.pop("disabled_reason", UNSET)
        disabled_reason: Union[Unset, ModelRouteMemberHealthDisabledReason]
        if isinstance(_disabled_reason,  Unset):
            disabled_reason = UNSET
        else:
            disabled_reason = ModelRouteMemberHealthDisabledReason(_disabled_reason)




        drain_active = d.pop("drain_active", UNSET)

        ttft_ms = d.pop("ttft_ms", UNSET)

        tps = d.pop("tps", UNSET)

        _active_cooldown_until = d.pop("active_cooldown_until", UNSET)
        active_cooldown_until: Union[Unset, datetime.datetime]
        if isinstance(_active_cooldown_until,  Unset):
            active_cooldown_until = UNSET
        else:
            active_cooldown_until = isoparse(_active_cooldown_until)




        model_route_member_health = cls(
            member_index=member_index,
            provider_id=provider_id,
            provider_name=provider_name,
            provider_kind=provider_kind,
            provider_status=provider_status,
            backend_model=backend_model,
            protocol=protocol,
            priority=priority,
            weight=weight,
            enabled=enabled,
            status=status,
            accounts=accounts,
            member_id=member_id,
            disabled_reason=disabled_reason,
            drain_active=drain_active,
            ttft_ms=ttft_ms,
            tps=tps,
            active_cooldown_until=active_cooldown_until,
        )


        model_route_member_health.additional_properties = d
        return model_route_member_health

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
