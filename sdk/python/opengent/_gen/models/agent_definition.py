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

from ..models.agent_definition_kind import AgentDefinitionKind
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.agent_acp_spec import AgentACPSpec





T = TypeVar("T", bound="AgentDefinition")



@_attrs_define
class AgentDefinition:
    """ 
        Attributes:
            id (str):
            key (str):
            kind (AgentDefinitionKind): `builtin` 是 T3 原生 Provider（预装在 Runtime 镜像中）；`acp` 是经审核的 ACP Agent（M6，D-074），
                条目由平台预置，版本必须固定制品，租户启用后才会下发。
            display_name (str):
            t3_provider (str): 对应的 T3 Provider（claude、codex、cursor、opencode 等；ACP 条目为 acpRegistry）
            executable (str):
            env_requirements (list[str]): 所需环境变量，例如 ANTHROPIC_API_KEY
            auth_methods (list[str]): 平台模式只使用 api_key（需求文档 §9.2）
            enabled_by_default (bool):
            acp (Union[Unset, AgentACPSpec]): ACP 条目的启动与认证约定（只读，由平台预置）。只在 `kind=acp` 时出现。
     """

    id: str
    key: str
    kind: AgentDefinitionKind
    display_name: str
    t3_provider: str
    executable: str
    env_requirements: list[str]
    auth_methods: list[str]
    enabled_by_default: bool
    acp: Union[Unset, 'AgentACPSpec'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.agent_acp_spec import AgentACPSpec
        id = self.id

        key = self.key

        kind = self.kind.value

        display_name = self.display_name

        t3_provider = self.t3_provider

        executable = self.executable

        env_requirements = self.env_requirements



        auth_methods = self.auth_methods



        enabled_by_default = self.enabled_by_default

        acp: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.acp, Unset):
            acp = self.acp.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "key": key,
            "kind": kind,
            "display_name": display_name,
            "t3_provider": t3_provider,
            "executable": executable,
            "env_requirements": env_requirements,
            "auth_methods": auth_methods,
            "enabled_by_default": enabled_by_default,
        })
        if acp is not UNSET:
            field_dict["acp"] = acp

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_acp_spec import AgentACPSpec
        d = dict(src_dict)
        id = d.pop("id")

        key = d.pop("key")

        kind = AgentDefinitionKind(d.pop("kind"))




        display_name = d.pop("display_name")

        t3_provider = d.pop("t3_provider")

        executable = d.pop("executable")

        env_requirements = cast(list[str], d.pop("env_requirements"))


        auth_methods = cast(list[str], d.pop("auth_methods"))


        enabled_by_default = d.pop("enabled_by_default")

        _acp = d.pop("acp", UNSET)
        acp: Union[Unset, AgentACPSpec]
        if isinstance(_acp,  Unset):
            acp = UNSET
        else:
            acp = AgentACPSpec.from_dict(_acp)




        agent_definition = cls(
            id=id,
            key=key,
            kind=kind,
            display_name=display_name,
            t3_provider=t3_provider,
            executable=executable,
            env_requirements=env_requirements,
            auth_methods=auth_methods,
            enabled_by_default=enabled_by_default,
            acp=acp,
        )


        agent_definition.additional_properties = d
        return agent_definition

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
