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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.package_source import PackageSource





T = TypeVar("T", bound="SkillVersion")



@_attrs_define
class SkillVersion:
    """ 
        Attributes:
            id (str):
            version (int):
            sha256 (str):
            size_bytes (int):
            source (PackageSource):
            git_commit (str):
            created_by (str):
            created_at (datetime.datetime):
     """

    id: str
    version: int
    sha256: str
    size_bytes: int
    source: 'PackageSource'
    git_commit: str
    created_by: str
    created_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.package_source import PackageSource
        id = self.id

        version = self.version

        sha256 = self.sha256

        size_bytes = self.size_bytes

        source = self.source.to_dict()

        git_commit = self.git_commit

        created_by = self.created_by

        created_at = self.created_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "version": version,
            "sha256": sha256,
            "size_bytes": size_bytes,
            "source": source,
            "git_commit": git_commit,
            "created_by": created_by,
            "created_at": created_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.package_source import PackageSource
        d = dict(src_dict)
        id = d.pop("id")

        version = d.pop("version")

        sha256 = d.pop("sha256")

        size_bytes = d.pop("size_bytes")

        source = PackageSource.from_dict(d.pop("source"))




        git_commit = d.pop("git_commit")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        skill_version = cls(
            id=id,
            version=version,
            sha256=sha256,
            size_bytes=size_bytes,
            source=source,
            git_commit=git_commit,
            created_by=created_by,
            created_at=created_at,
        )


        skill_version.additional_properties = d
        return skill_version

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
