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

from ..models.agent_plugin_agent import AgentPluginAgent
from ..models.agent_plugin_mode import AgentPluginMode
from ..models.agent_plugin_status import AgentPluginStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.plugin_secret_ref import PluginSecretRef





T = TypeVar("T", bound="AgentPlugin")



@_attrs_define
class AgentPlugin:
    """ 
        Attributes:
            id (str):
            name (str):
            description (str):
            agent (AgentPluginAgent):
            status (AgentPluginStatus):
            mode (AgentPluginMode):
            current_version (int): 已确认发布的版本号；0 表示还没有
            secret_refs (list['PluginSecretRef']):
            created_by (str):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
     """

    id: str
    name: str
    description: str
    agent: AgentPluginAgent
    status: AgentPluginStatus
    mode: AgentPluginMode
    current_version: int
    secret_refs: list['PluginSecretRef']
    created_by: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.plugin_secret_ref import PluginSecretRef
        id = self.id

        name = self.name

        description = self.description

        agent = self.agent.value

        status = self.status.value

        mode = self.mode.value

        current_version = self.current_version

        secret_refs = []
        for secret_refs_item_data in self.secret_refs:
            secret_refs_item = secret_refs_item_data.to_dict()
            secret_refs.append(secret_refs_item)



        created_by = self.created_by

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "name": name,
            "description": description,
            "agent": agent,
            "status": status,
            "mode": mode,
            "current_version": current_version,
            "secret_refs": secret_refs,
            "created_by": created_by,
            "created_at": created_at,
            "updated_at": updated_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.plugin_secret_ref import PluginSecretRef
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        description = d.pop("description")

        agent = AgentPluginAgent(d.pop("agent"))




        status = AgentPluginStatus(d.pop("status"))




        mode = AgentPluginMode(d.pop("mode"))




        current_version = d.pop("current_version")

        secret_refs = []
        _secret_refs = d.pop("secret_refs")
        for secret_refs_item_data in (_secret_refs):
            secret_refs_item = PluginSecretRef.from_dict(secret_refs_item_data)



            secret_refs.append(secret_refs_item)


        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        agent_plugin = cls(
            id=id,
            name=name,
            description=description,
            agent=agent,
            status=status,
            mode=mode,
            current_version=current_version,
            secret_refs=secret_refs,
            created_by=created_by,
            created_at=created_at,
            updated_at=updated_at,
        )


        agent_plugin.additional_properties = d
        return agent_plugin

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
