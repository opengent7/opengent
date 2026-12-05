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
from ..models.update_gateway_mcp_server_request_status import (
  UpdateGatewayMcpServerRequestStatus,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.gateway_mcp_remote import GatewayMcpRemote





T = TypeVar("T", bound="UpdateGatewayMcpServerRequest")



@_attrs_define
class UpdateGatewayMcpServerRequest:
    """ 
        Attributes:
            remote (GatewayMcpRemote):
            description (Union[Unset, str]):
            expected_config_version (Union[Unset, int]): 乐观并发保护：提供时必须在服务端事务行锁内与当前 `config_version` 一致，否则返回 `409
                CONFLICT`（防止旧编辑窗口覆盖并发配置变更）。
            applicable_agents (Union[Unset, list[AgentKind]]):
            status (Union[Unset, UpdateGatewayMcpServerRequestStatus]):
     """

    remote: 'GatewayMcpRemote'
    description: Union[Unset, str] = UNSET
    expected_config_version: Union[Unset, int] = UNSET
    applicable_agents: Union[Unset, list[AgentKind]] = UNSET
    status: Union[Unset, UpdateGatewayMcpServerRequestStatus] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.gateway_mcp_remote import GatewayMcpRemote
        remote = self.remote.to_dict()

        description = self.description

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
            "remote": remote,
        })
        if description is not UNSET:
            field_dict["description"] = description
        if expected_config_version is not UNSET:
            field_dict["expected_config_version"] = expected_config_version
        if applicable_agents is not UNSET:
            field_dict["applicable_agents"] = applicable_agents
        if status is not UNSET:
            field_dict["status"] = status

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.gateway_mcp_remote import GatewayMcpRemote
        d = dict(src_dict)
        remote = GatewayMcpRemote.from_dict(d.pop("remote"))




        description = d.pop("description", UNSET)

        expected_config_version = d.pop("expected_config_version", UNSET)

        applicable_agents: Union[Unset, list[AgentKind]] = UNSET
        _applicable_agents = d.pop("applicable_agents", UNSET)
        if not isinstance(_applicable_agents, Unset):
            applicable_agents = []
            for applicable_agents_item_data in _applicable_agents:
                applicable_agents_item = AgentKind(applicable_agents_item_data)



                applicable_agents.append(applicable_agents_item)


        _status = d.pop("status", UNSET)
        status: Union[Unset, UpdateGatewayMcpServerRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = UpdateGatewayMcpServerRequestStatus(_status)




        update_gateway_mcp_server_request = cls(
            remote=remote,
            description=description,
            expected_config_version=expected_config_version,
            applicable_agents=applicable_agents,
            status=status,
        )


        update_gateway_mcp_server_request.additional_properties = d
        return update_gateway_mcp_server_request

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
