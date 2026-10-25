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

from ..models.instance_agent_version_choice_not_applied_reason import (
  InstanceAgentVersionChoiceNotAppliedReason,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.instance_agent_version_options import InstanceAgentVersionOptions





T = TypeVar("T", bound="InstanceAgentVersionChoice")



@_attrs_define
class InstanceAgentVersionChoice:
    """ 实例可选的 Agent 版本（第 249、321 项，`getInstanceAgentVersions`）。

        Attributes:
            member_version_choice (bool): 租户是否允许成员为自己的实例选择版本（租户的 Agent 制品策略 `member_version_choice`）
            applies (bool): 选择是否对这个实例起作用（实际的 Agent CLI 来源为 `package`、Runtime 声明了 agent-packages、机器是 Docker 或 SSH）
            runtime_version (str): 判断兼容性所用的 Runtime 版本（实例下次启动使用的版本）；读取不到时为空
            agents (list['InstanceAgentVersionOptions']):
            not_applied_reason (Union[Unset, InstanceAgentVersionChoiceNotAppliedReason]): `applies` 为 false
                的原因：`cli_source_image` 实例使用镜像中的 CLI（Agent CLI 来源为 `image` 或部署没有配置对象存储），
                `runtime_unsupported` 实例的 Runtime 版本不支持制品，`target_unsupported` 机器不能挂载制品（K8s、沙箱平台）。
                `applies` 为 true 时省略
     """

    member_version_choice: bool
    applies: bool
    runtime_version: str
    agents: list['InstanceAgentVersionOptions']
    not_applied_reason: Union[Unset, InstanceAgentVersionChoiceNotAppliedReason] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_agent_version_options import InstanceAgentVersionOptions
        member_version_choice = self.member_version_choice

        applies = self.applies

        runtime_version = self.runtime_version

        agents = []
        for agents_item_data in self.agents:
            agents_item = agents_item_data.to_dict()
            agents.append(agents_item)



        not_applied_reason: Union[Unset, str] = UNSET
        if not isinstance(self.not_applied_reason, Unset):
            not_applied_reason = self.not_applied_reason.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "member_version_choice": member_version_choice,
            "applies": applies,
            "runtime_version": runtime_version,
            "agents": agents,
        })
        if not_applied_reason is not UNSET:
            field_dict["not_applied_reason"] = not_applied_reason

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_agent_version_options import InstanceAgentVersionOptions
        d = dict(src_dict)
        member_version_choice = d.pop("member_version_choice")

        applies = d.pop("applies")

        runtime_version = d.pop("runtime_version")

        agents = []
        _agents = d.pop("agents")
        for agents_item_data in (_agents):
            agents_item = InstanceAgentVersionOptions.from_dict(agents_item_data)



            agents.append(agents_item)


        _not_applied_reason = d.pop("not_applied_reason", UNSET)
        not_applied_reason: Union[Unset, InstanceAgentVersionChoiceNotAppliedReason]
        if isinstance(_not_applied_reason,  Unset):
            not_applied_reason = UNSET
        else:
            not_applied_reason = InstanceAgentVersionChoiceNotAppliedReason(_not_applied_reason)




        instance_agent_version_choice = cls(
            member_version_choice=member_version_choice,
            applies=applies,
            runtime_version=runtime_version,
            agents=agents,
            not_applied_reason=not_applied_reason,
        )


        instance_agent_version_choice.additional_properties = d
        return instance_agent_version_choice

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
