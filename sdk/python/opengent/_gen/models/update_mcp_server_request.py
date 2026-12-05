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
from ..models.update_mcp_server_request_status import UpdateMcpServerRequestStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.direct_mcp_remote import DirectMcpRemote
  from ..models.mcp_stdio import McpStdio





T = TypeVar("T", bound="UpdateMcpServerRequest")



@_attrs_define
class UpdateMcpServerRequest:
    """ 
        Attributes:
            description (Union[Unset, str]):
            stdio (Union[Unset, McpStdio]):
            remote (Union[Unset, DirectMcpRemote]):
            expected_config_version (Union[Unset, int]): 乐观并发保护：提供时必须在服务端事务行锁内与当前 `config_version` 一致，否则返回 `409
                CONFLICT`（防止旧编辑窗口覆盖并发配置变更）。
            applicable_agents (Union[Unset, list[AgentKind]]):
            status (Union[Unset, UpdateMcpServerRequestStatus]):
     """

    description: Union[Unset, str] = UNSET
    stdio: Union[Unset, 'McpStdio'] = UNSET
    remote: Union[Unset, 'DirectMcpRemote'] = UNSET
    expected_config_version: Union[Unset, int] = UNSET
    applicable_agents: Union[Unset, list[AgentKind]] = UNSET
    status: Union[Unset, UpdateMcpServerRequestStatus] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.direct_mcp_remote import DirectMcpRemote
        from ..models.mcp_stdio import McpStdio
        description = self.description

        stdio: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.stdio, Unset):
            stdio = self.stdio.to_dict()

        remote: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.remote, Unset):
            remote = self.remote.to_dict()

        expected_config_version = self.expected_config_version

        applicable_agents: Union[Unset, list[str]] = UNSET
        if not isinstance(self.applicable_agents, Unset):
            applicable_agents = []
            for applicable_agents_item_data in self.applicable_agents:
                applicable_agents_item = applicable_agents_item_data.value
                applicable_agents.append(applicable_agents_item)



        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if description is not UNSET:
            field_dict["description"] = description
        if stdio is not UNSET:
            field_dict["stdio"] = stdio
        if remote is not UNSET:
            field_dict["remote"] = remote
        if expected_config_version is not UNSET:
            field_dict["expected_config_version"] = expected_config_version
        if applicable_agents is not UNSET:
            field_dict["applicable_agents"] = applicable_agents
        if status is not UNSET:
            field_dict["status"] = status

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.direct_mcp_remote import DirectMcpRemote
        from ..models.mcp_stdio import McpStdio
        d = dict(src_dict)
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




        expected_config_version = d.pop("expected_config_version", UNSET)

        applicable_agents: Union[Unset, list[AgentKind]] = UNSET
        _applicable_agents = d.pop("applicable_agents", UNSET)
        if not isinstance(_applicable_agents, Unset):
            applicable_agents = []
            for applicable_agents_item_data in _applicable_agents:
                applicable_agents_item = AgentKind(applicable_agents_item_data)



                applicable_agents.append(applicable_agents_item)


        _status = d.pop("status", UNSET)
        status: Union[Unset, UpdateMcpServerRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = UpdateMcpServerRequestStatus(_status)




        update_mcp_server_request = cls(
            description=description,
            stdio=stdio,
            remote=remote,
            expected_config_version=expected_config_version,
            applicable_agents=applicable_agents,
            status=status,
        )


        update_mcp_server_request.additional_properties = d
        return update_mcp_server_request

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
