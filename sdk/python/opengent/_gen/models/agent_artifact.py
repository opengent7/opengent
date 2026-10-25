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

from ..models.agent_artifact_platform import AgentArtifactPlatform
from ..models.agent_artifact_source import AgentArtifactSource
from ..models.agent_artifact_status import AgentArtifactStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="AgentArtifact")



@_attrs_define
class AgentArtifact:
    """ Agent 版本在一个平台上的制品（tar.gz，按 SHA-256 内容寻址存放在对象存储）。

        Attributes:
            platform (AgentArtifactPlatform):
            status (AgentArtifactStatus): pending 等待拉取，fetching 正在拉取，ready 可用，failed 重试 3 次后仍失败（见 error）
            source (AgentArtifactSource):
            sha256 (str): 整个 tar.gz 的 SHA-256；未就绪时为空
            size_bytes (int):
            error (str): 最近一次拉取失败的原因
            updated_at (datetime.datetime):
            ready_at (Union[Unset, datetime.datetime]):
     """

    platform: AgentArtifactPlatform
    status: AgentArtifactStatus
    source: AgentArtifactSource
    sha256: str
    size_bytes: int
    error: str
    updated_at: datetime.datetime
    ready_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        platform = self.platform.value

        status = self.status.value

        source = self.source.value

        sha256 = self.sha256

        size_bytes = self.size_bytes

        error = self.error

        updated_at = self.updated_at.isoformat()

        ready_at: Union[Unset, str] = UNSET
        if not isinstance(self.ready_at, Unset):
            ready_at = self.ready_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "platform": platform,
            "status": status,
            "source": source,
            "sha256": sha256,
            "size_bytes": size_bytes,
            "error": error,
            "updated_at": updated_at,
        })
        if ready_at is not UNSET:
            field_dict["ready_at"] = ready_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        platform = AgentArtifactPlatform(d.pop("platform"))




        status = AgentArtifactStatus(d.pop("status"))




        source = AgentArtifactSource(d.pop("source"))




        sha256 = d.pop("sha256")

        size_bytes = d.pop("size_bytes")

        error = d.pop("error")

        updated_at = isoparse(d.pop("updated_at"))




        _ready_at = d.pop("ready_at", UNSET)
        ready_at: Union[Unset, datetime.datetime]
        if isinstance(_ready_at,  Unset):
            ready_at = UNSET
        else:
            ready_at = isoparse(_ready_at)




        agent_artifact = cls(
            platform=platform,
            status=status,
            source=source,
            sha256=sha256,
            size_bytes=size_bytes,
            error=error,
            updated_at=updated_at,
            ready_at=ready_at,
        )


        agent_artifact.additional_properties = d
        return agent_artifact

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
