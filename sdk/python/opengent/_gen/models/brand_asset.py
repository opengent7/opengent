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

T = TypeVar("T", bound="BrandAsset")



@_attrs_define
class BrandAsset:
    """ 
        Attributes:
            id (str):
            content_type (str):
            size_bytes (int):
            sha256 (str):
            url (str): 读取地址（相对平台根路径）
            created_at (datetime.datetime):
     """

    id: str
    content_type: str
    size_bytes: int
    sha256: str
    url: str
    created_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        content_type = self.content_type

        size_bytes = self.size_bytes

        sha256 = self.sha256

        url = self.url

        created_at = self.created_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "content_type": content_type,
            "size_bytes": size_bytes,
            "sha256": sha256,
            "url": url,
            "created_at": created_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        content_type = d.pop("content_type")

        size_bytes = d.pop("size_bytes")

        sha256 = d.pop("sha256")

        url = d.pop("url")

        created_at = isoparse(d.pop("created_at"))




        brand_asset = cls(
            id=id,
            content_type=content_type,
            size_bytes=size_bytes,
            sha256=sha256,
            url=url,
            created_at=created_at,
        )


        brand_asset.additional_properties = d
        return brand_asset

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
