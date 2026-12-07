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

from ..models.agent_kind import AgentKind
from ..models.mcp_server_delivery_mode import McpServerDeliveryMode
from ..models.mcp_server_kind import McpServerKind
from ..models.mcp_server_mode import McpServerMode
from ..models.mcp_server_scope import McpServerScope
from ..models.mcp_server_status import McpServerStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.mcp_remote import McpRemote
  from ..models.mcp_stdio import McpStdio





T = TypeVar("T", bound="McpServer")



@_attrs_define
class McpServer:
    """ 
        Attributes:
            id (str):
            scope (McpServerScope):
            name (str):
            description (str):
            kind (McpServerKind):
            applicable_agents (list[AgentKind]):
            status (McpServerStatus):
            mode (McpServerMode):
            config_version (int):
            created_by (str):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            project_id (Union[Unset, str]):
            stdio (Union[Unset, McpStdio]):
            remote (Union[Unset, McpRemote]):
            uncovered_domains (Union[Unset, list[str]]): 远程 MCP 需要但尚未放行的域名（新建、修改与详情中返回，界面据此提示管理员确认，见 `allowMcpServerEgress`）
            delivery_mode (Union[Unset, McpServerDeliveryMode]): 远程 MCP 当前持久化的连接方式（仅 `kind = remote` 时返回，D-126）：`gateway`
                经平台 Gateway mTLS 代理按次鉴权、在 Gateway 内存中注入凭据并记录元数据审计，
                真实密钥不进入实例且无需配置实例出站白名单；`direct` 由实例直接连接远程地址。
     """

    id: str
    scope: McpServerScope
    name: str
    description: str
    kind: McpServerKind
    applicable_agents: list[AgentKind]
    status: McpServerStatus
    mode: McpServerMode
    config_version: int
    created_by: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    project_id: Union[Unset, str] = UNSET
    stdio: Union[Unset, 'McpStdio'] = UNSET
    remote: Union[Unset, 'McpRemote'] = UNSET
    uncovered_domains: Union[Unset, list[str]] = UNSET
    delivery_mode: Union[Unset, McpServerDeliveryMode] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.mcp_remote import McpRemote
        from ..models.mcp_stdio import McpStdio
        id = self.id

        scope = self.scope.value

        name = self.name

        description = self.description

        kind = self.kind.value

        applicable_agents = []
        for applicable_agents_item_data in self.applicable_agents:
            applicable_agents_item = applicable_agents_item_data.value
            applicable_agents.append(applicable_agents_item)



        status = self.status.value

        mode = self.mode.value

        config_version = self.config_version

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        project_id = self.project_id

        stdio: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.stdio, Unset):
            stdio = self.stdio.to_dict()

        remote: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.remote, Unset):
            remote = self.remote.to_dict()

        uncovered_domains: Union[Unset, list[str]] = UNSET
        if not isinstance(self.uncovered_domains, Unset):
            uncovered_domains = self.uncovered_domains



        delivery_mode: Union[Unset, str] = UNSET
        if not isinstance(self.delivery_mode, Unset):
            delivery_mode = self.delivery_mode.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "scope": scope,
            "name": name,
            "description": description,
            "kind": kind,
            "applicable_agents": applicable_agents,
            "status": status,
            "mode": mode,
            "config_version": config_version,
            "created_by": created_by,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if stdio is not UNSET:
            field_dict["stdio"] = stdio
        if remote is not UNSET:
            field_dict["remote"] = remote
        if uncovered_domains is not UNSET:
            field_dict["uncovered_domains"] = uncovered_domains
        if delivery_mode is not UNSET:
            field_dict["delivery_mode"] = delivery_mode

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.mcp_remote import McpRemote
        from ..models.mcp_stdio import McpStdio
        d = dict(src_dict)
        id = d.pop("id")

        scope = McpServerScope(d.pop("scope"))




        name = d.pop("name")

        description = d.pop("description")

        kind = McpServerKind(d.pop("kind"))




        applicable_agents = []
        _applicable_agents = d.pop("applicable_agents")
        for applicable_agents_item_data in (_applicable_agents):
            applicable_agents_item = AgentKind(applicable_agents_item_data)



            applicable_agents.append(applicable_agents_item)


        status = McpServerStatus(d.pop("status"))




        mode = McpServerMode(d.pop("mode"))




        config_version = d.pop("config_version")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        project_id = d.pop("project_id", UNSET)

        _stdio = d.pop("stdio", UNSET)
        stdio: Union[Unset, McpStdio]
        if isinstance(_stdio,  Unset):
            stdio = UNSET
        else:
            stdio = McpStdio.from_dict(_stdio)




        _remote = d.pop("remote", UNSET)
        remote: Union[Unset, McpRemote]
        if isinstance(_remote,  Unset):
            remote = UNSET
        else:
            remote = McpRemote.from_dict(_remote)




        uncovered_domains = cast(list[str], d.pop("uncovered_domains", UNSET))


        _delivery_mode = d.pop("delivery_mode", UNSET)
        delivery_mode: Union[Unset, McpServerDeliveryMode]
        if isinstance(_delivery_mode,  Unset):
            delivery_mode = UNSET
        else:
            delivery_mode = McpServerDeliveryMode(_delivery_mode)




        mcp_server = cls(
            id=id,
            scope=scope,
            name=name,
            description=description,
            kind=kind,
            applicable_agents=applicable_agents,
            status=status,
            mode=mode,
            config_version=config_version,
            created_by=created_by,
            created_at=created_at,
            updated_at=updated_at,
            project_id=project_id,
            stdio=stdio,
            remote=remote,
            uncovered_domains=uncovered_domains,
            delivery_mode=delivery_mode,
        )


        mcp_server.additional_properties = d
        return mcp_server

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
