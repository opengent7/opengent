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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.custom_image_verification import CustomImageVerification





T = TypeVar("T", bound="UpdateCustomImageRequest")



@_attrs_define
class UpdateCustomImageRequest:
    """ 
        Attributes:
            name (Union[Unset, str]):
            description (Union[Unset, str]):
            allowed_project_ids (Union[Unset, list[str]]):
            auto_rebuild (Union[Unset, bool]):
            verification (Union[Unset, CustomImageVerification]): 在线验证使用的项目、所有者与实例规格（所有者必须是该项目的成员；规格缺省为项目默认规格）；空对象表示未设置。
                没有设置时，项目自用镜像用该项目与构建的发起人验证，租户公用镜像跳过在线验证（只做构建机上的结构检查与冒烟）。
     """

    name: Union[Unset, str] = UNSET
    description: Union[Unset, str] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    auto_rebuild: Union[Unset, bool] = UNSET
    verification: Union[Unset, 'CustomImageVerification'] = UNSET





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_verification import CustomImageVerification
        name = self.name

        description = self.description

        allowed_project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_project_ids, Unset):
            allowed_project_ids = self.allowed_project_ids



        auto_rebuild = self.auto_rebuild

        verification: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.verification, Unset):
            verification = self.verification.to_dict()


        field_dict: dict[str, Any] = {}

        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if description is not UNSET:
            field_dict["description"] = description
        if allowed_project_ids is not UNSET:
            field_dict["allowed_project_ids"] = allowed_project_ids
        if auto_rebuild is not UNSET:
            field_dict["auto_rebuild"] = auto_rebuild
        if verification is not UNSET:
            field_dict["verification"] = verification

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_verification import CustomImageVerification
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        description = d.pop("description", UNSET)

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        auto_rebuild = d.pop("auto_rebuild", UNSET)

        _verification = d.pop("verification", UNSET)
        verification: Union[Unset, CustomImageVerification]
        if isinstance(_verification,  Unset):
            verification = UNSET
        else:
            verification = CustomImageVerification.from_dict(_verification)




        if d:
            raise ValueError(f"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}")

        update_custom_image_request = cls(
            name=name,
            description=description,
            allowed_project_ids=allowed_project_ids,
            auto_rebuild=auto_rebuild,
            verification=verification,
        )

        return update_custom_image_request

