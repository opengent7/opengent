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
from ..models.skill_mode import SkillMode
from ..models.skill_scope import SkillScope
from ..models.skill_status import SkillStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="Skill")



@_attrs_define
class Skill:
    """ 
        Attributes:
            id (str):
            scope (SkillScope):
            name (str):
            description (str):
            applicable_agents (list[AgentKind]):
            status (SkillStatus):
            mode (SkillMode): 本层（或查询的项目中）生效的下发方式
            current_version (int): 当前版本号；0 表示还没有版本
            created_by (str):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            project_id (Union[Unset, str]):
     """

    id: str
    scope: SkillScope
    name: str
    description: str
    applicable_agents: list[AgentKind]
    status: SkillStatus
    mode: SkillMode
    current_version: int
    created_by: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    project_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        scope = self.scope.value

        name = self.name

        description = self.description

        applicable_agents = []
        for applicable_agents_item_data in self.applicable_agents:
            applicable_agents_item = applicable_agents_item_data.value
            applicable_agents.append(applicable_agents_item)



        status = self.status.value

        mode = self.mode.value

        current_version = self.current_version

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        project_id = self.project_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "scope": scope,
            "name": name,
            "description": description,
            "applicable_agents": applicable_agents,
            "status": status,
            "mode": mode,
            "current_version": current_version,
            "created_by": created_by,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        scope = SkillScope(d.pop("scope"))




        name = d.pop("name")

        description = d.pop("description")

        applicable_agents = []
        _applicable_agents = d.pop("applicable_agents")
        for applicable_agents_item_data in (_applicable_agents):
            applicable_agents_item = AgentKind(applicable_agents_item_data)



            applicable_agents.append(applicable_agents_item)


        status = SkillStatus(d.pop("status"))




        mode = SkillMode(d.pop("mode"))




        current_version = d.pop("current_version")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        project_id = d.pop("project_id", UNSET)

        skill = cls(
            id=id,
            scope=scope,
            name=name,
            description=description,
            applicable_agents=applicable_agents,
            status=status,
            mode=mode,
            current_version=current_version,
            created_by=created_by,
            created_at=created_at,
            updated_at=updated_at,
            project_id=project_id,
        )


        skill.additional_properties = d
        return skill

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
