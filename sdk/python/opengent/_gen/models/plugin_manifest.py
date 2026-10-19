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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.plugin_hook import PluginHook
  from ..models.plugin_mcp_server import PluginMcpServer





T = TypeVar("T", bound="PluginManifest")



@_attrs_define
class PluginManifest:
    """ 插件审查摘要（由平台从插件清单与约定目录解析）

        Attributes:
            name (str):
            version (str):
            description (str):
            commands (list[str]):
            agents (list[str]):
            skills (list[str]):
            hooks (list['PluginHook']):
            mcp_servers (list['PluginMcpServer']):
            apps (list[str]):
            env (list[str]): 插件引用的环境变量（需要在 secret_refs 中选择密钥）
            domains (list[str]): 插件中远程 MCP Server 的域名
     """

    name: str
    version: str
    description: str
    commands: list[str]
    agents: list[str]
    skills: list[str]
    hooks: list['PluginHook']
    mcp_servers: list['PluginMcpServer']
    apps: list[str]
    env: list[str]
    domains: list[str]
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.plugin_hook import PluginHook
        from ..models.plugin_mcp_server import PluginMcpServer
        name = self.name

        version = self.version

        description = self.description

        commands = self.commands



        agents = self.agents



        skills = self.skills



        hooks = []
        for hooks_item_data in self.hooks:
            hooks_item = hooks_item_data.to_dict()
            hooks.append(hooks_item)



        mcp_servers = []
        for mcp_servers_item_data in self.mcp_servers:
            mcp_servers_item = mcp_servers_item_data.to_dict()
            mcp_servers.append(mcp_servers_item)



        apps = self.apps



        env = self.env



        domains = self.domains




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "version": version,
            "description": description,
            "commands": commands,
            "agents": agents,
            "skills": skills,
            "hooks": hooks,
            "mcp_servers": mcp_servers,
            "apps": apps,
            "env": env,
            "domains": domains,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.plugin_hook import PluginHook
        from ..models.plugin_mcp_server import PluginMcpServer
        d = dict(src_dict)
        name = d.pop("name")

        version = d.pop("version")

        description = d.pop("description")

        commands = cast(list[str], d.pop("commands"))


        agents = cast(list[str], d.pop("agents"))


        skills = cast(list[str], d.pop("skills"))


        hooks = []
        _hooks = d.pop("hooks")
        for hooks_item_data in (_hooks):
            hooks_item = PluginHook.from_dict(hooks_item_data)



            hooks.append(hooks_item)


        mcp_servers = []
        _mcp_servers = d.pop("mcp_servers")
        for mcp_servers_item_data in (_mcp_servers):
            mcp_servers_item = PluginMcpServer.from_dict(mcp_servers_item_data)



            mcp_servers.append(mcp_servers_item)


        apps = cast(list[str], d.pop("apps"))


        env = cast(list[str], d.pop("env"))


        domains = cast(list[str], d.pop("domains"))


        plugin_manifest = cls(
            name=name,
            version=version,
            description=description,
            commands=commands,
            agents=agents,
            skills=skills,
            hooks=hooks,
            mcp_servers=mcp_servers,
            apps=apps,
            env=env,
            domains=domains,
        )


        plugin_manifest.additional_properties = d
        return plugin_manifest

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
