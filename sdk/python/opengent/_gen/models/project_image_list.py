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
  from ..models.project_image import ProjectImage
  from ..models.project_image_list_effective_default import (
    ProjectImageListEffectiveDefault,
  )





T = TypeVar("T", bound="ProjectImageList")



@_attrs_define
class ProjectImageList:
    """ 
        Attributes:
            items (list['ProjectImage']):
            effective_default (ProjectImageListEffectiveDefault):
            member_image_choice (bool):
            can_choose (bool):
            standard_image_choice (bool): 项目是否允许成员显式选择平台标准镜像（第 77 项）
            can_choose_standard (bool): 调用者能否在创建实例时显式选择平台标准镜像（`use_standard_image`）
            project_default_custom_image_id (Union[Unset, str]): 配置的项目默认镜像（可能已不可选）；未设置时省略
            tenant_default_custom_image_id (Union[Unset, str]): 配置的租户默认镜像（可能已不可选或对本项目不可用）；未设置时省略
     """

    items: list['ProjectImage']
    effective_default: 'ProjectImageListEffectiveDefault'
    member_image_choice: bool
    can_choose: bool
    standard_image_choice: bool
    can_choose_standard: bool
    project_default_custom_image_id: Union[Unset, str] = UNSET
    tenant_default_custom_image_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.project_image import ProjectImage
        from ..models.project_image_list_effective_default import (
          ProjectImageListEffectiveDefault,
        )
        items = []
        for items_item_data in self.items:
            items_item = items_item_data.to_dict()
            items.append(items_item)



        effective_default = self.effective_default.to_dict()

        member_image_choice = self.member_image_choice

        can_choose = self.can_choose

        standard_image_choice = self.standard_image_choice

        can_choose_standard = self.can_choose_standard

        project_default_custom_image_id = self.project_default_custom_image_id

        tenant_default_custom_image_id = self.tenant_default_custom_image_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "items": items,
            "effective_default": effective_default,
            "member_image_choice": member_image_choice,
            "can_choose": can_choose,
            "standard_image_choice": standard_image_choice,
            "can_choose_standard": can_choose_standard,
        })
        if project_default_custom_image_id is not UNSET:
            field_dict["project_default_custom_image_id"] = project_default_custom_image_id
        if tenant_default_custom_image_id is not UNSET:
            field_dict["tenant_default_custom_image_id"] = tenant_default_custom_image_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.project_image import ProjectImage
        from ..models.project_image_list_effective_default import (
          ProjectImageListEffectiveDefault,
        )
        d = dict(src_dict)
        items = []
        _items = d.pop("items")
        for items_item_data in (_items):
            items_item = ProjectImage.from_dict(items_item_data)



            items.append(items_item)


        effective_default = ProjectImageListEffectiveDefault.from_dict(d.pop("effective_default"))




        member_image_choice = d.pop("member_image_choice")

        can_choose = d.pop("can_choose")

        standard_image_choice = d.pop("standard_image_choice")

        can_choose_standard = d.pop("can_choose_standard")

        project_default_custom_image_id = d.pop("project_default_custom_image_id", UNSET)

        tenant_default_custom_image_id = d.pop("tenant_default_custom_image_id", UNSET)

        project_image_list = cls(
            items=items,
            effective_default=effective_default,
            member_image_choice=member_image_choice,
            can_choose=can_choose,
            standard_image_choice=standard_image_choice,
            can_choose_standard=can_choose_standard,
            project_default_custom_image_id=project_default_custom_image_id,
            tenant_default_custom_image_id=tenant_default_custom_image_id,
        )


        project_image_list.additional_properties = d
        return project_image_list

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
