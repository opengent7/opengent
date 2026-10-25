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

from ..models.agent_version_channel import AgentVersionChannel
from ..models.agent_version_status import AgentVersionStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.agent_artifact import AgentArtifact
  from ..models.agent_packages import AgentPackages





T = TypeVar("T", bound="AgentVersion")



@_attrs_define
class AgentVersion:
    """ 
        Attributes:
            id (str):
            agent_key (str):
            version (str):
            status (AgentVersionStatus):
            compatible_runtime (str): 兼容的 Runtime 版本范围，例如 ">=rt-1.0.0"
            blocked_reason (str):
            created_at (datetime.datetime):
            packages (Union[Unset, AgentPackages]): ACP 版本固定的制品，`npm` 与 `binary` 二选一（M6 A1）。
                npm：`npm` 为精确的 `<包名>@<版本>`（包名与条目一致、版本与本版本一致），`integrity` 为 npm registry 的 `dist.integrity`（sha512）。
                binary：按平台记录 https 下载地址、必填的 `sha256` 与解压后的命令相对路径。内置 Agent 不接受制品。
            channel (Union[Unset, AgentVersionChannel]):
            released_at (Union[Unset, datetime.datetime]):
            artifacts (Union[Unset, list['AgentArtifact']]): 制品（Agent Package，需求文档 §9.3），每个平台一项；没有拉取或上传过的平台不出现。ACP Agent 使用
                `packages`，没有制品。
     """

    id: str
    agent_key: str
    version: str
    status: AgentVersionStatus
    compatible_runtime: str
    blocked_reason: str
    created_at: datetime.datetime
    packages: Union[Unset, 'AgentPackages'] = UNSET
    channel: Union[Unset, AgentVersionChannel] = UNSET
    released_at: Union[Unset, datetime.datetime] = UNSET
    artifacts: Union[Unset, list['AgentArtifact']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.agent_artifact import AgentArtifact
        from ..models.agent_packages import AgentPackages
        id = self.id

        agent_key = self.agent_key

        version = self.version

        status = self.status.value

        compatible_runtime = self.compatible_runtime

        blocked_reason = self.blocked_reason

        created_at = self.created_at.isoformat()

        packages: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.packages, Unset):
            packages = self.packages.to_dict()

        channel: Union[Unset, str] = UNSET
        if not isinstance(self.channel, Unset):
            channel = self.channel.value


        released_at: Union[Unset, str] = UNSET
        if not isinstance(self.released_at, Unset):
            released_at = self.released_at.isoformat()

        artifacts: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.artifacts, Unset):
            artifacts = []
            for artifacts_item_data in self.artifacts:
                artifacts_item = artifacts_item_data.to_dict()
                artifacts.append(artifacts_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "agent_key": agent_key,
            "version": version,
            "status": status,
            "compatible_runtime": compatible_runtime,
            "blocked_reason": blocked_reason,
            "created_at": created_at,
        })
        if packages is not UNSET:
            field_dict["packages"] = packages
        if channel is not UNSET:
            field_dict["channel"] = channel
        if released_at is not UNSET:
            field_dict["released_at"] = released_at
        if artifacts is not UNSET:
            field_dict["artifacts"] = artifacts

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.agent_artifact import AgentArtifact
        from ..models.agent_packages import AgentPackages
        d = dict(src_dict)
        id = d.pop("id")

        agent_key = d.pop("agent_key")

        version = d.pop("version")

        status = AgentVersionStatus(d.pop("status"))




        compatible_runtime = d.pop("compatible_runtime")

        blocked_reason = d.pop("blocked_reason")

        created_at = isoparse(d.pop("created_at"))




        _packages = d.pop("packages", UNSET)
        packages: Union[Unset, AgentPackages]
        if isinstance(_packages,  Unset):
            packages = UNSET
        else:
            packages = AgentPackages.from_dict(_packages)




        _channel = d.pop("channel", UNSET)
        channel: Union[Unset, AgentVersionChannel]
        if isinstance(_channel,  Unset):
            channel = UNSET
        else:
            channel = AgentVersionChannel(_channel)




        _released_at = d.pop("released_at", UNSET)
        released_at: Union[Unset, datetime.datetime]
        if isinstance(_released_at,  Unset):
            released_at = UNSET
        else:
            released_at = isoparse(_released_at)




        artifacts = []
        _artifacts = d.pop("artifacts", UNSET)
        for artifacts_item_data in (_artifacts or []):
            artifacts_item = AgentArtifact.from_dict(artifacts_item_data)



            artifacts.append(artifacts_item)


        agent_version = cls(
            id=id,
            agent_key=agent_key,
            version=version,
            status=status,
            compatible_runtime=compatible_runtime,
            blocked_reason=blocked_reason,
            created_at=created_at,
            packages=packages,
            channel=channel,
            released_at=released_at,
            artifacts=artifacts,
        )


        agent_version.additional_properties = d
        return agent_version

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
