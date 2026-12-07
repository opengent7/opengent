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

from ..types import UNSET, Unset

T = TypeVar("T", bound="ResetModelRouteGroupCooldownResponse")



@_attrs_define
class ResetModelRouteGroupCooldownResponse:
    """ 重置路由组冷却或 Drain 游标的结果统计（D-125）。

        Attributes:
            route_group_id (str):
            revision_id (str):
            cleared_cooldowns (int):
            cleared_sunk (int):
            cleared_slow_starts (int):
            drain_reset (bool):
            reset_at (datetime.datetime):
     """

    route_group_id: str
    revision_id: str
    cleared_cooldowns: int
    cleared_sunk: int
    cleared_slow_starts: int
    drain_reset: bool
    reset_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        route_group_id = self.route_group_id

        revision_id = self.revision_id

        cleared_cooldowns = self.cleared_cooldowns

        cleared_sunk = self.cleared_sunk

        cleared_slow_starts = self.cleared_slow_starts

        drain_reset = self.drain_reset

        reset_at = self.reset_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "route_group_id": route_group_id,
            "revision_id": revision_id,
            "cleared_cooldowns": cleared_cooldowns,
            "cleared_sunk": cleared_sunk,
            "cleared_slow_starts": cleared_slow_starts,
            "drain_reset": drain_reset,
            "reset_at": reset_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        route_group_id = d.pop("route_group_id")

        revision_id = d.pop("revision_id")

        cleared_cooldowns = d.pop("cleared_cooldowns")

        cleared_sunk = d.pop("cleared_sunk")

        cleared_slow_starts = d.pop("cleared_slow_starts")

        drain_reset = d.pop("drain_reset")

        reset_at = isoparse(d.pop("reset_at"))




        reset_model_route_group_cooldown_response = cls(
            route_group_id=route_group_id,
            revision_id=revision_id,
            cleared_cooldowns=cleared_cooldowns,
            cleared_sunk=cleared_sunk,
            cleared_slow_starts=cleared_slow_starts,
            drain_reset=drain_reset,
            reset_at=reset_at,
        )


        reset_model_route_group_cooldown_response.additional_properties = d
        return reset_model_route_group_cooldown_response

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
