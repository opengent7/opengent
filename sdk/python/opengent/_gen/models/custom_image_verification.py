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

T = TypeVar("T", bound="CustomImageVerification")



@_attrs_define
class CustomImageVerification:
    """ 在线验证使用的项目与所有者（所有者必须是该项目的成员）；空对象表示未设置

        Attributes:
            project_id (Union[Unset, str]):
            owner_id (Union[Unset, str]):
     """

    project_id: Union[Unset, str] = UNSET
    owner_id: Union[Unset, str] = UNSET





    def to_dict(self) -> dict[str, Any]:
        project_id = self.project_id

        owner_id = self.owner_id


        field_dict: dict[str, Any] = {}

        field_dict.update({
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if owner_id is not UNSET:
            field_dict["owner_id"] = owner_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        project_id = d.pop("project_id", UNSET)

        owner_id = d.pop("owner_id", UNSET)

        custom_image_verification = cls(
            project_id=project_id,
            owner_id=owner_id,
        )

        return custom_image_verification

