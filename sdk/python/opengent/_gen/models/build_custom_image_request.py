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
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="BuildCustomImageRequest")



@_attrs_define
class BuildCustomImageRequest:
    """ 
        Attributes:
            revision (Union[Unset, int]):
            runtime_version_id (Union[Unset, str]): Runtime 版本 ID 或版本号；缺省为平台默认版本
     """

    revision: Union[Unset, int] = UNSET
    runtime_version_id: Union[Unset, str] = UNSET





    def to_dict(self) -> dict[str, Any]:
        revision = self.revision

        runtime_version_id = self.runtime_version_id


        field_dict: dict[str, Any] = {}

        field_dict.update({
        })
        if revision is not UNSET:
            field_dict["revision"] = revision
        if runtime_version_id is not UNSET:
            field_dict["runtime_version_id"] = runtime_version_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        revision = d.pop("revision", UNSET)

        runtime_version_id = d.pop("runtime_version_id", UNSET)

        if d:
            raise ValueError(f"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}")

        build_custom_image_request = cls(
            revision=revision,
            runtime_version_id=runtime_version_id,
        )

        return build_custom_image_request

