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

from ..models.create_runtime_rollout_request_strategy import (
    CreateRuntimeRolloutRequestStrategy,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="CreateRuntimeRolloutRequest")



@_attrs_define
class CreateRuntimeRolloutRequest:
    """ 
        Attributes:
            runtime_version_id (str):
            strategy (CreateRuntimeRolloutRequestStrategy):
            force (Union[Unset, bool]):  Default: False.
            reason (Union[Unset, str]): force=true 时必填；绕过验证门禁并审计
            canary_percent (Union[Unset, int]): 仅 canary 使用；其他策略为 100 Default: 100.
            failure_threshold_percent (Union[Unset, int]):  Default: 20.
     """

    runtime_version_id: str
    strategy: CreateRuntimeRolloutRequestStrategy
    force: Union[Unset, bool] = False
    reason: Union[Unset, str] = UNSET
    canary_percent: Union[Unset, int] = 100
    failure_threshold_percent: Union[Unset, int] = 20
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        runtime_version_id = self.runtime_version_id

        strategy = self.strategy.value

        force = self.force

        reason = self.reason

        canary_percent = self.canary_percent

        failure_threshold_percent = self.failure_threshold_percent


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "runtime_version_id": runtime_version_id,
            "strategy": strategy,
        })
        if force is not UNSET:
            field_dict["force"] = force
        if reason is not UNSET:
            field_dict["reason"] = reason
        if canary_percent is not UNSET:
            field_dict["canary_percent"] = canary_percent
        if failure_threshold_percent is not UNSET:
            field_dict["failure_threshold_percent"] = failure_threshold_percent

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        runtime_version_id = d.pop("runtime_version_id")

        strategy = CreateRuntimeRolloutRequestStrategy(d.pop("strategy"))




        force = d.pop("force", UNSET)

        reason = d.pop("reason", UNSET)

        canary_percent = d.pop("canary_percent", UNSET)

        failure_threshold_percent = d.pop("failure_threshold_percent", UNSET)

        create_runtime_rollout_request = cls(
            runtime_version_id=runtime_version_id,
            strategy=strategy,
            force=force,
            reason=reason,
            canary_percent=canary_percent,
            failure_threshold_percent=failure_threshold_percent,
        )


        create_runtime_rollout_request.additional_properties = d
        return create_runtime_rollout_request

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
