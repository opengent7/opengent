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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.package_source import PackageSource
  from ..models.plugin_manifest import PluginManifest





T = TypeVar("T", bound="AgentPluginVersion")



@_attrs_define
class AgentPluginVersion:
    """ 
        Attributes:
            id (str):
            version (int):
            sha256 (str):
            size_bytes (int):
            source (PackageSource):
            git_commit (str):
            manifest (PluginManifest): 插件审查摘要（由平台从插件清单与约定目录解析）
            approved (bool):
            created_by (str):
            created_at (datetime.datetime):
            uncovered_domains (Union[Unset, list[str]]): 该版本需要但尚未放行的域名（界面据此提示管理员确认）
            approved_by (Union[Unset, str]):
            approved_at (Union[Unset, datetime.datetime]):
     """

    id: str
    version: int
    sha256: str
    size_bytes: int
    source: 'PackageSource'
    git_commit: str
    manifest: 'PluginManifest'
    approved: bool
    created_by: str
    created_at: datetime.datetime
    uncovered_domains: Union[Unset, list[str]] = UNSET
    approved_by: Union[Unset, str] = UNSET
    approved_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.package_source import PackageSource
        from ..models.plugin_manifest import PluginManifest
        id = self.id

        version = self.version

        sha256 = self.sha256

        size_bytes = self.size_bytes

        source = self.source.to_dict()

        git_commit = self.git_commit

        manifest = self.manifest.to_dict()

        approved = self.approved

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        uncovered_domains: Union[Unset, list[str]] = UNSET
        if not isinstance(self.uncovered_domains, Unset):
            uncovered_domains = self.uncovered_domains



        approved_by = self.approved_by

        approved_at: Union[Unset, str] = UNSET
        if not isinstance(self.approved_at, Unset):
            approved_at = self.approved_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "version": version,
            "sha256": sha256,
            "size_bytes": size_bytes,
            "source": source,
            "git_commit": git_commit,
            "manifest": manifest,
            "approved": approved,
            "created_by": created_by,
            "created_at": created_at,
        })
        if uncovered_domains is not UNSET:
            field_dict["uncovered_domains"] = uncovered_domains
        if approved_by is not UNSET:
            field_dict["approved_by"] = approved_by
        if approved_at is not UNSET:
            field_dict["approved_at"] = approved_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.package_source import PackageSource
        from ..models.plugin_manifest import PluginManifest
        d = dict(src_dict)
        id = d.pop("id")

        version = d.pop("version")

        sha256 = d.pop("sha256")

        size_bytes = d.pop("size_bytes")

        source = PackageSource.from_dict(d.pop("source"))




        git_commit = d.pop("git_commit")

        manifest = PluginManifest.from_dict(d.pop("manifest"))




        approved = d.pop("approved")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        uncovered_domains = cast(list[str], d.pop("uncovered_domains", UNSET))


        approved_by = d.pop("approved_by", UNSET)

        _approved_at = d.pop("approved_at", UNSET)
        approved_at: Union[Unset, datetime.datetime]
        if isinstance(_approved_at,  Unset):
            approved_at = UNSET
        else:
            approved_at = isoparse(_approved_at)




        agent_plugin_version = cls(
            id=id,
            version=version,
            sha256=sha256,
            size_bytes=size_bytes,
            source=source,
            git_commit=git_commit,
            manifest=manifest,
            approved=approved,
            created_by=created_by,
            created_at=created_at,
            uncovered_domains=uncovered_domains,
            approved_by=approved_by,
            approved_at=approved_at,
        )


        agent_plugin_version.additional_properties = d
        return agent_plugin_version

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
