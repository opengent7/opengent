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

from ..models.runtime_rollout_status import RuntimeRolloutStatus
from ..models.runtime_rollout_strategy import RuntimeRolloutStrategy
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.runtime_rollout_progress import RuntimeRolloutProgress





T = TypeVar("T", bound="RuntimeRollout")



@_attrs_define
class RuntimeRollout:
    """ 
        Attributes:
            id (str):
            runtime_version_id (str):
            strategy (RuntimeRolloutStrategy):
            canary_percent (int):
            failure_threshold_percent (int):
            status (RuntimeRolloutStatus):
            pause_reason (str):
            created_by (str):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            progress (RuntimeRolloutProgress):
     """

    id: str
    runtime_version_id: str
    strategy: RuntimeRolloutStrategy
    canary_percent: int
    failure_threshold_percent: int
    status: RuntimeRolloutStatus
    pause_reason: str
    created_by: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    progress: 'RuntimeRolloutProgress'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.runtime_rollout_progress import RuntimeRolloutProgress
        id = self.id

        runtime_version_id = self.runtime_version_id

        strategy = self.strategy.value

        canary_percent = self.canary_percent

        failure_threshold_percent = self.failure_threshold_percent

        status = self.status.value

        pause_reason = self.pause_reason

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        progress = self.progress.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "runtime_version_id": runtime_version_id,
            "strategy": strategy,
            "canary_percent": canary_percent,
            "failure_threshold_percent": failure_threshold_percent,
            "status": status,
            "pause_reason": pause_reason,
            "created_by": created_by,
            "created_at": created_at,
            "updated_at": updated_at,
            "progress": progress,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.runtime_rollout_progress import RuntimeRolloutProgress
        d = dict(src_dict)
        id = d.pop("id")

        runtime_version_id = d.pop("runtime_version_id")

        strategy = RuntimeRolloutStrategy(d.pop("strategy"))




        canary_percent = d.pop("canary_percent")

        failure_threshold_percent = d.pop("failure_threshold_percent")

        status = RuntimeRolloutStatus(d.pop("status"))




        pause_reason = d.pop("pause_reason")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        progress = RuntimeRolloutProgress.from_dict(d.pop("progress"))




        runtime_rollout = cls(
            id=id,
            runtime_version_id=runtime_version_id,
            strategy=strategy,
            canary_percent=canary_percent,
            failure_threshold_percent=failure_threshold_percent,
            status=status,
            pause_reason=pause_reason,
            created_by=created_by,
            created_at=created_at,
            updated_at=updated_at,
            progress=progress,
        )


        runtime_rollout.additional_properties = d
        return runtime_rollout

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
