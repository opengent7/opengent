from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.brand_asset_upload_content_type import BrandAssetUploadContentType
from ..types import UNSET, Unset

T = TypeVar("T", bound="BrandAssetUpload")



@_attrs_define
class BrandAssetUpload:
    """ 
        Attributes:
            content_type (BrandAssetUploadContentType):
            data (str): 图片内容（标准 Base64）
     """

    content_type: BrandAssetUploadContentType
    data: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        content_type = self.content_type.value

        data = self.data


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "content_type": content_type,
            "data": data,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        content_type = BrandAssetUploadContentType(d.pop("content_type"))




        data = d.pop("data")

        brand_asset_upload = cls(
            content_type=content_type,
            data=data,
        )


        brand_asset_upload.additional_properties = d
        return brand_asset_upload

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
