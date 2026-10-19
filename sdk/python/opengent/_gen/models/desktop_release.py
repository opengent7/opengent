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

from ..models.create_desktop_release_request_platform import (
  CreateDesktopReleaseRequestPlatform,
)
from ..models.desktop_channel import DesktopChannel
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.desktop_release_file import DesktopReleaseFile





T = TypeVar("T", bound="DesktopRelease")



@_attrs_define
class DesktopRelease:
    """ 
        Attributes:
            version (str): 严格 SemVer，不带 v 前缀。 Example: 1.2.0.
            channel (DesktopChannel):  Example: stable.
            platform (CreateDesktopReleaseRequestPlatform):  Example: mac.
            arch (str):  Example: arm64.
            files (list['DesktopReleaseFile']):
            sha256 (str): 主安装包的 SHA-256 十六进制值。 Example: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.
            staging_percentage (int):  Default: 100. Example: 25.
            id (str):  Example: drl_01j9z3k6x8q2w5e7r9t1y3u5i7.
            created_by (str):  Example: usr_01j9z3k6x8q2w5e7r9t1y3u5i7.
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
     """

    version: str
    channel: DesktopChannel
    platform: CreateDesktopReleaseRequestPlatform
    arch: str
    files: list['DesktopReleaseFile']
    sha256: str
    id: str
    created_by: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    staging_percentage: int = 100
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.desktop_release_file import DesktopReleaseFile
        version = self.version

        channel = self.channel.value

        platform = self.platform.value

        arch = self.arch

        files = []
        for files_item_data in self.files:
            files_item = files_item_data.to_dict()
            files.append(files_item)



        sha256 = self.sha256

        staging_percentage = self.staging_percentage

        id = self.id

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "version": version,
            "channel": channel,
            "platform": platform,
            "arch": arch,
            "files": files,
            "sha256": sha256,
            "staging_percentage": staging_percentage,
            "id": id,
            "created_by": created_by,
            "created_at": created_at,
            "updated_at": updated_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.desktop_release_file import DesktopReleaseFile
        d = dict(src_dict)
        version = d.pop("version")

        channel = DesktopChannel(d.pop("channel"))




        platform = CreateDesktopReleaseRequestPlatform(d.pop("platform"))




        arch = d.pop("arch")

        files = []
        _files = d.pop("files")
        for files_item_data in (_files):
            files_item = DesktopReleaseFile.from_dict(files_item_data)



            files.append(files_item)


        sha256 = d.pop("sha256")

        staging_percentage = d.pop("staging_percentage")

        id = d.pop("id")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        desktop_release = cls(
            version=version,
            channel=channel,
            platform=platform,
            arch=arch,
            files=files,
            sha256=sha256,
            staging_percentage=staging_percentage,
            id=id,
            created_by=created_by,
            created_at=created_at,
            updated_at=updated_at,
        )


        desktop_release.additional_properties = d
        return desktop_release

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
