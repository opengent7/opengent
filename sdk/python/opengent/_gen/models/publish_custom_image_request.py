from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="PublishCustomImageRequest")



@_attrs_define
class PublishCustomImageRequest:
    """ 
        Attributes:
            revision (int):
     """

    revision: int





    def to_dict(self) -> dict[str, Any]:
        revision = self.revision


        field_dict: dict[str, Any] = {}

        field_dict.update({
            "revision": revision,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        revision = d.pop("revision")

        publish_custom_image_request = cls(
            revision=revision,
        )

        return publish_custom_image_request

