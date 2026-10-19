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

from ..models.runtime_feature import RuntimeFeature
from ..models.runtime_version_status import RuntimeVersionStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.runtime_verification_summary import RuntimeVerificationSummary
  from ..models.runtime_version_agent_constraints import RuntimeVersionAgentConstraints





T = TypeVar("T", bound="RuntimeVersion")



@_attrs_define
class RuntimeVersion:
    """ 
        Attributes:
            id (str):
            version (str):
            image (str): 固定 digest 的镜像引用
            t3_version (str):
            runtime_agent_version (str):
            min_client_version (str):
            agent_constraints (RuntimeVersionAgentConstraints): 各 Agent 的兼容版本范围，键为 Agent key
            features (list[RuntimeFeature]):
            status (RuntimeVersionStatus):
            is_default (bool):
            blocked_reason (str):
            created_at (datetime.datetime):
            latest_verification (Union[Unset, RuntimeVerificationSummary]):
     """

    id: str
    version: str
    image: str
    t3_version: str
    runtime_agent_version: str
    min_client_version: str
    agent_constraints: 'RuntimeVersionAgentConstraints'
    features: list[RuntimeFeature]
    status: RuntimeVersionStatus
    is_default: bool
    blocked_reason: str
    created_at: datetime.datetime
    latest_verification: Union[Unset, 'RuntimeVerificationSummary'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.runtime_verification_summary import RuntimeVerificationSummary
        from ..models.runtime_version_agent_constraints import (
          RuntimeVersionAgentConstraints,
        )
        id = self.id

        version = self.version

        image = self.image

        t3_version = self.t3_version

        runtime_agent_version = self.runtime_agent_version

        min_client_version = self.min_client_version

        agent_constraints = self.agent_constraints.to_dict()

        features = []
        for features_item_data in self.features:
            features_item = features_item_data.value
            features.append(features_item)



        status = self.status.value

        is_default = self.is_default

        blocked_reason = self.blocked_reason

        created_at = self.created_at.isoformat()

        latest_verification: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.latest_verification, Unset):
            latest_verification = self.latest_verification.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "version": version,
            "image": image,
            "t3_version": t3_version,
            "runtime_agent_version": runtime_agent_version,
            "min_client_version": min_client_version,
            "agent_constraints": agent_constraints,
            "features": features,
            "status": status,
            "is_default": is_default,
            "blocked_reason": blocked_reason,
            "created_at": created_at,
        })
        if latest_verification is not UNSET:
            field_dict["latest_verification"] = latest_verification

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.runtime_verification_summary import RuntimeVerificationSummary
        from ..models.runtime_version_agent_constraints import (
          RuntimeVersionAgentConstraints,
        )
        d = dict(src_dict)
        id = d.pop("id")

        version = d.pop("version")

        image = d.pop("image")

        t3_version = d.pop("t3_version")

        runtime_agent_version = d.pop("runtime_agent_version")

        min_client_version = d.pop("min_client_version")

        agent_constraints = RuntimeVersionAgentConstraints.from_dict(d.pop("agent_constraints"))




        features = []
        _features = d.pop("features")
        for features_item_data in (_features):
            features_item = RuntimeFeature(features_item_data)



            features.append(features_item)


        status = RuntimeVersionStatus(d.pop("status"))




        is_default = d.pop("is_default")

        blocked_reason = d.pop("blocked_reason")

        created_at = isoparse(d.pop("created_at"))




        _latest_verification = d.pop("latest_verification", UNSET)
        latest_verification: Union[Unset, RuntimeVerificationSummary]
        if isinstance(_latest_verification,  Unset):
            latest_verification = UNSET
        else:
            latest_verification = RuntimeVerificationSummary.from_dict(_latest_verification)




        runtime_version = cls(
            id=id,
            version=version,
            image=image,
            t3_version=t3_version,
            runtime_agent_version=runtime_agent_version,
            min_client_version=min_client_version,
            agent_constraints=agent_constraints,
            features=features,
            status=status,
            is_default=is_default,
            blocked_reason=blocked_reason,
            created_at=created_at,
            latest_verification=latest_verification,
        )


        runtime_version.additional_properties = d
        return runtime_version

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
