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

from ..models.create_target_request_access_mode import CreateTargetRequestAccessMode
from ..models.create_target_request_min_sandbox_level import (
  CreateTargetRequestMinSandboxLevel,
)
from ..models.create_target_request_type import CreateTargetRequestType
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.create_target_request_labels import CreateTargetRequestLabels
  from ..models.sandbox_target_input import SandboxTargetInput





T = TypeVar("T", bound="CreateTargetRequest")



@_attrs_define
class CreateTargetRequest:
    """ 
        Attributes:
            name (str):
            type_ (CreateTargetRequestType):
            access_mode (Union[Unset, CreateTargetRequestAccessMode]): `api`（K8s API 直连）只适用于
                `kubernetes`；创建后不能修改，同一个集群只能选择一种方式 Default: CreateTargetRequestAccessMode.AGENT.
            min_sandbox_level (Union[Unset, CreateTargetRequestMinSandboxLevel]):  Default:
                CreateTargetRequestMinSandboxLevel.STANDARD.
            labels (Union[Unset, CreateTargetRequestLabels]):
            sandbox (Union[Unset, SandboxTargetInput]): `type=sandbox` 时必填（需求文档 §8.8.3）。创建后驱动与托管方式不能修改；API Key
                另行填写（`setTargetSandboxCredential`）。
     """

    name: str
    type_: CreateTargetRequestType
    access_mode: Union[Unset, CreateTargetRequestAccessMode] = CreateTargetRequestAccessMode.AGENT
    min_sandbox_level: Union[Unset, CreateTargetRequestMinSandboxLevel] = CreateTargetRequestMinSandboxLevel.STANDARD
    labels: Union[Unset, 'CreateTargetRequestLabels'] = UNSET
    sandbox: Union[Unset, 'SandboxTargetInput'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.create_target_request_labels import CreateTargetRequestLabels
        from ..models.sandbox_target_input import SandboxTargetInput
        name = self.name

        type_ = self.type_.value

        access_mode: Union[Unset, str] = UNSET
        if not isinstance(self.access_mode, Unset):
            access_mode = self.access_mode.value


        min_sandbox_level: Union[Unset, str] = UNSET
        if not isinstance(self.min_sandbox_level, Unset):
            min_sandbox_level = self.min_sandbox_level.value


        labels: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()

        sandbox: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.sandbox, Unset):
            sandbox = self.sandbox.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "type": type_,
        })
        if access_mode is not UNSET:
            field_dict["access_mode"] = access_mode
        if min_sandbox_level is not UNSET:
            field_dict["min_sandbox_level"] = min_sandbox_level
        if labels is not UNSET:
            field_dict["labels"] = labels
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.create_target_request_labels import CreateTargetRequestLabels
        from ..models.sandbox_target_input import SandboxTargetInput
        d = dict(src_dict)
        name = d.pop("name")

        type_ = CreateTargetRequestType(d.pop("type"))




        _access_mode = d.pop("access_mode", UNSET)
        access_mode: Union[Unset, CreateTargetRequestAccessMode]
        if isinstance(_access_mode,  Unset):
            access_mode = UNSET
        else:
            access_mode = CreateTargetRequestAccessMode(_access_mode)




        _min_sandbox_level = d.pop("min_sandbox_level", UNSET)
        min_sandbox_level: Union[Unset, CreateTargetRequestMinSandboxLevel]
        if isinstance(_min_sandbox_level,  Unset):
            min_sandbox_level = UNSET
        else:
            min_sandbox_level = CreateTargetRequestMinSandboxLevel(_min_sandbox_level)




        _labels = d.pop("labels", UNSET)
        labels: Union[Unset, CreateTargetRequestLabels]
        if isinstance(_labels,  Unset):
            labels = UNSET
        else:
            labels = CreateTargetRequestLabels.from_dict(_labels)




        _sandbox = d.pop("sandbox", UNSET)
        sandbox: Union[Unset, SandboxTargetInput]
        if isinstance(_sandbox,  Unset):
            sandbox = UNSET
        else:
            sandbox = SandboxTargetInput.from_dict(_sandbox)




        create_target_request = cls(
            name=name,
            type_=type_,
            access_mode=access_mode,
            min_sandbox_level=min_sandbox_level,
            labels=labels,
            sandbox=sandbox,
        )


        create_target_request.additional_properties = d
        return create_target_request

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
