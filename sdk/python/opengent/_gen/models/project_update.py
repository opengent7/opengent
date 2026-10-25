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

from ..models.project_update_model_key_issuers import ProjectUpdateModelKeyIssuers
from ..types import UNSET, Unset

T = TypeVar("T", bound="ProjectUpdate")



@_attrs_define
class ProjectUpdate:
    """ 
        Attributes:
            name (Union[Unset, str]):
            description (Union[Unset, str]):
            default_custom_image_id (Union[None, Unset, str]): 项目默认镜像：对本项目可用、已发布且未弃用的自定义镜像。省略时不修改，null 清除。不可选时
                `INVALID_ARGUMENT`
                （`details.reason`：`not_published`、`deprecated`、`not_available_to_project`），不存在时 `NOT_FOUND`。
            member_image_choice (Union[Unset, bool]): 是否允许项目成员选择镜像
            standard_image_choice (Union[Unset, bool]): 是否允许项目成员在创建实例时显式选择平台标准镜像（第 77 项）
            model_key_issuers (Union[Unset, ProjectUpdateModelKeyIssuers]): 本项目谁能签发模型 API Key（D-084 第 151
                项），省略时不修改。项目管理员可以设为 `project_admins`（收紧）或 `inherit`；租户策略为
                `project_admins` 时设为 `all_members` 需要租户管理员（否则 `PERMISSION_DENIED`，`details.reason=tenant_admin_required`），
                租户策略 `model_virtual_key_project_admins_loosen` 开启时项目管理员也可以（第 157 项）。
     """

    name: Union[Unset, str] = UNSET
    description: Union[Unset, str] = UNSET
    default_custom_image_id: Union[None, Unset, str] = UNSET
    member_image_choice: Union[Unset, bool] = UNSET
    standard_image_choice: Union[Unset, bool] = UNSET
    model_key_issuers: Union[Unset, ProjectUpdateModelKeyIssuers] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        name = self.name

        description = self.description

        default_custom_image_id: Union[None, Unset, str]
        if isinstance(self.default_custom_image_id, Unset):
            default_custom_image_id = UNSET
        else:
            default_custom_image_id = self.default_custom_image_id

        member_image_choice = self.member_image_choice

        standard_image_choice = self.standard_image_choice

        model_key_issuers: Union[Unset, str] = UNSET
        if not isinstance(self.model_key_issuers, Unset):
            model_key_issuers = self.model_key_issuers.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if description is not UNSET:
            field_dict["description"] = description
        if default_custom_image_id is not UNSET:
            field_dict["default_custom_image_id"] = default_custom_image_id
        if member_image_choice is not UNSET:
            field_dict["member_image_choice"] = member_image_choice
        if standard_image_choice is not UNSET:
            field_dict["standard_image_choice"] = standard_image_choice
        if model_key_issuers is not UNSET:
            field_dict["model_key_issuers"] = model_key_issuers

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        description = d.pop("description", UNSET)

        def _parse_default_custom_image_id(data: object) -> Union[None, Unset, str]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(Union[None, Unset, str], data)

        default_custom_image_id = _parse_default_custom_image_id(d.pop("default_custom_image_id", UNSET))


        member_image_choice = d.pop("member_image_choice", UNSET)

        standard_image_choice = d.pop("standard_image_choice", UNSET)

        _model_key_issuers = d.pop("model_key_issuers", UNSET)
        model_key_issuers: Union[Unset, ProjectUpdateModelKeyIssuers]
        if isinstance(_model_key_issuers,  Unset):
            model_key_issuers = UNSET
        else:
            model_key_issuers = ProjectUpdateModelKeyIssuers(_model_key_issuers)




        project_update = cls(
            name=name,
            description=description,
            default_custom_image_id=default_custom_image_id,
            member_image_choice=member_image_choice,
            standard_image_choice=standard_image_choice,
            model_key_issuers=model_key_issuers,
        )


        project_update.additional_properties = d
        return project_update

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
