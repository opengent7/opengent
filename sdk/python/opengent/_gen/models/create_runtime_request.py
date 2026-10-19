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

from ..models.runtime_feature import RuntimeFeature
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.create_runtime_request_agent_constraints import (
    CreateRuntimeRequestAgentConstraints,
  )





T = TypeVar("T", bound="CreateRuntimeRequest")



@_attrs_define
class CreateRuntimeRequest:
    """ 
        Attributes:
            version (str):
            image (str):
            t3_version (str):
            runtime_agent_version (Union[Unset, str]):
            min_client_version (Union[Unset, str]):
            agent_constraints (Union[Unset, CreateRuntimeRequestAgentConstraints]):
            features (Union[Unset, list[RuntimeFeature]]):
     """

    version: str
    image: str
    t3_version: str
    runtime_agent_version: Union[Unset, str] = UNSET
    min_client_version: Union[Unset, str] = UNSET
    agent_constraints: Union[Unset, 'CreateRuntimeRequestAgentConstraints'] = UNSET
    features: Union[Unset, list[RuntimeFeature]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.create_runtime_request_agent_constraints import (
          CreateRuntimeRequestAgentConstraints,
        )
        version = self.version

        image = self.image

        t3_version = self.t3_version

        runtime_agent_version = self.runtime_agent_version

        min_client_version = self.min_client_version

        agent_constraints: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.agent_constraints, Unset):
            agent_constraints = self.agent_constraints.to_dict()

        features: Union[Unset, list[str]] = UNSET
        if not isinstance(self.features, Unset):
            features = []
            for features_item_data in self.features:
                features_item = features_item_data.value
                features.append(features_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "version": version,
            "image": image,
            "t3_version": t3_version,
        })
        if runtime_agent_version is not UNSET:
            field_dict["runtime_agent_version"] = runtime_agent_version
        if min_client_version is not UNSET:
            field_dict["min_client_version"] = min_client_version
        if agent_constraints is not UNSET:
            field_dict["agent_constraints"] = agent_constraints
        if features is not UNSET:
            field_dict["features"] = features

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.create_runtime_request_agent_constraints import (
          CreateRuntimeRequestAgentConstraints,
        )
        d = dict(src_dict)
        version = d.pop("version")

        image = d.pop("image")

        t3_version = d.pop("t3_version")

        runtime_agent_version = d.pop("runtime_agent_version", UNSET)

        min_client_version = d.pop("min_client_version", UNSET)

        _agent_constraints = d.pop("agent_constraints", UNSET)
        agent_constraints: Union[Unset, CreateRuntimeRequestAgentConstraints]
        if isinstance(_agent_constraints,  Unset):
            agent_constraints = UNSET
        else:
            agent_constraints = CreateRuntimeRequestAgentConstraints.from_dict(_agent_constraints)




        features = []
        _features = d.pop("features", UNSET)
        for features_item_data in (_features or []):
            features_item = RuntimeFeature(features_item_data)



            features.append(features_item)


        create_runtime_request = cls(
            version=version,
            image=image,
            t3_version=t3_version,
            runtime_agent_version=runtime_agent_version,
            min_client_version=min_client_version,
            agent_constraints=agent_constraints,
            features=features,
        )


        create_runtime_request.additional_properties = d
        return create_runtime_request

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
