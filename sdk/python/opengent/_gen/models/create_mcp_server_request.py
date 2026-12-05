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

from ..models.agent_kind import AgentKind
from ..models.capability_mode import CapabilityMode
from ..models.create_mcp_server_request_kind import CreateMcpServerRequestKind
from ..models.create_mcp_server_request_scope import CreateMcpServerRequestScope
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.direct_mcp_remote import DirectMcpRemote
  from ..models.mcp_stdio import McpStdio





T = TypeVar("T", bound="CreateMcpServerRequest")



@_attrs_define
class CreateMcpServerRequest:
    """ 
        Attributes:
            scope (CreateMcpServerRequestScope):
            name (str):
            kind (CreateMcpServerRequestKind):
            project_id (Union[Unset, str]):
            description (Union[Unset, str]):
            stdio (Union[Unset, McpStdio]):
            remote (Union[Unset, DirectMcpRemote]):
            applicable_agents (Union[Unset, list[AgentKind]]):
            mode (Union[Unset, CapabilityMode]): 下发方式：default 默认启用；optional 可选
     """

    scope: CreateMcpServerRequestScope
    name: str
    kind: CreateMcpServerRequestKind
    project_id: Union[Unset, str] = UNSET
    description: Union[Unset, str] = UNSET
    stdio: Union[Unset, 'McpStdio'] = UNSET
    remote: Union[Unset, 'DirectMcpRemote'] = UNSET
    applicable_agents: Union[Unset, list[AgentKind]] = UNSET
    mode: Union[Unset, CapabilityMode] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.direct_mcp_remote import DirectMcpRemote
        from ..models.mcp_stdio import McpStdio
        scope = self.scope.value

        name = self.name

        kind = self.kind.value

        project_id = self.project_id

        description = self.description

        stdio: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.stdio, Unset):
            stdio = self.stdio.to_dict()

        remote: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.remote, Unset):
            remote = self.remote.to_dict()

        applicable_agents: Union[Unset, list[str]] = UNSET
        if not isinstance(self.applicable_agents, Unset):
            applicable_agents = []
            for applicable_agents_item_data in self.applicable_agents:
                applicable_agents_item = applicable_agents_item_data.value
                applicable_agents.append(applicable_agents_item)



        mode: Union[Unset, str] = UNSET
        if not isinstance(self.mode, Unset):
            mode = self.mode.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "scope": scope,
            "name": name,
            "kind": kind,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if description is not UNSET:
            field_dict["description"] = description
        if stdio is not UNSET:
            field_dict["stdio"] = stdio
        if remote is not UNSET:
            field_dict["remote"] = remote
        if applicable_agents is not UNSET:
            field_dict["applicable_agents"] = applicable_agents
        if mode is not UNSET:
            field_dict["mode"] = mode

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.direct_mcp_remote import DirectMcpRemote
        from ..models.mcp_stdio import McpStdio
        d = dict(src_dict)
        scope = CreateMcpServerRequestScope(d.pop("scope"))




        name = d.pop("name")

        kind = CreateMcpServerRequestKind(d.pop("kind"))




        project_id = d.pop("project_id", UNSET)

        description = d.pop("description", UNSET)

        _stdio = d.pop("stdio", UNSET)
        stdio: Union[Unset, McpStdio]
        if isinstance(_stdio,  Unset):
            stdio = UNSET
        else:
            stdio = McpStdio.from_dict(_stdio)




        _remote = d.pop("remote", UNSET)
        remote: Union[Unset, DirectMcpRemote]
        if isinstance(_remote,  Unset):
            remote = UNSET
        else:
            remote = DirectMcpRemote.from_dict(_remote)




        applicable_agents: Union[Unset, list[AgentKind]] = UNSET
        _applicable_agents = d.pop("applicable_agents", UNSET)
        if not isinstance(_applicable_agents, Unset):
            applicable_agents = []
            for applicable_agents_item_data in _applicable_agents:
                applicable_agents_item = AgentKind(applicable_agents_item_data)



                applicable_agents.append(applicable_agents_item)


        _mode = d.pop("mode", UNSET)
        mode: Union[Unset, CapabilityMode]
        if isinstance(_mode,  Unset):
            mode = UNSET
        else:
            mode = CapabilityMode(_mode)




        create_mcp_server_request = cls(
            scope=scope,
            name=name,
            kind=kind,
            project_id=project_id,
            description=description,
            stdio=stdio,
            remote=remote,
            applicable_agents=applicable_agents,
            mode=mode,
        )


        create_mcp_server_request.additional_properties = d
        return create_mcp_server_request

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
