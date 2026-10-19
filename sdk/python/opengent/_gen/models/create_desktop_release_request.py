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

from ..models.create_desktop_release_request_platform import (
  CreateDesktopReleaseRequestPlatform,
)
from ..models.desktop_channel import DesktopChannel
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.desktop_release_file import DesktopReleaseFile





T = TypeVar("T", bound="CreateDesktopReleaseRequest")



@_attrs_define
class CreateDesktopReleaseRequest:
    """ 
        Attributes:
            version (str): 严格 SemVer，不带 v 前缀。 Example: 1.2.0.
            channel (DesktopChannel):  Example: stable.
            platform (CreateDesktopReleaseRequestPlatform):  Example: mac.
            arch (str):  Example: arm64.
            files (list['DesktopReleaseFile']):
            sha256 (str): 主安装包的 SHA-256 十六进制值。 Example: aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.
            staging_percentage (Union[Unset, int]):  Default: 100. Example: 25.
     """

    version: str
    channel: DesktopChannel
    platform: CreateDesktopReleaseRequestPlatform
    arch: str
    files: list['DesktopReleaseFile']
    sha256: str
    staging_percentage: Union[Unset, int] = 100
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


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "version": version,
            "channel": channel,
            "platform": platform,
            "arch": arch,
            "files": files,
            "sha256": sha256,
        })
        if staging_percentage is not UNSET:
            field_dict["staging_percentage"] = staging_percentage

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

        staging_percentage = d.pop("staging_percentage", UNSET)

        create_desktop_release_request = cls(
            version=version,
            channel=channel,
            platform=platform,
            arch=arch,
            files=files,
            sha256=sha256,
            staging_percentage=staging_percentage,
        )


        create_desktop_release_request.additional_properties = d
        return create_desktop_release_request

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
