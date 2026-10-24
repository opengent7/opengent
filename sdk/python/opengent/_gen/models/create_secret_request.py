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

from ..models.create_secret_request_scope import CreateSecretRequestScope
from ..models.create_secret_request_type import CreateSecretRequestType
from ..types import UNSET, Unset

T = TypeVar("T", bound="CreateSecretRequest")



@_attrs_define
class CreateSecretRequest:
    """ 
        Attributes:
            scope (CreateSecretRequestScope):
            name (str):
            type_ (CreateSecretRequestType):
            value (str):
            project_id (Union[Unset, str]): `scope=project` 时必填
            env_name (Union[Unset, str]): `env` 类型必填，形如 `GH_TOKEN`；不能使用 `OPENGENT_`、`T3CODE_` 前缀与 `PATH`、`HOME` 等保留名（超级管理员在
                `/platform/secret-env-settings` 放行的 `T3CODE_` 变量名除外）
            file_name (Union[Unset, str]): 缺省为 `name`
            description (Union[Unset, str]):
            allowed_project_ids (Union[Unset, list[str]]):
     """

    scope: CreateSecretRequestScope
    name: str
    type_: CreateSecretRequestType
    value: str
    project_id: Union[Unset, str] = UNSET
    env_name: Union[Unset, str] = UNSET
    file_name: Union[Unset, str] = UNSET
    description: Union[Unset, str] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        scope = self.scope.value

        name = self.name

        type_ = self.type_.value

        value = self.value

        project_id = self.project_id

        env_name = self.env_name

        file_name = self.file_name

        description = self.description

        allowed_project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_project_ids, Unset):
            allowed_project_ids = self.allowed_project_ids




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "scope": scope,
            "name": name,
            "type": type_,
            "value": value,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if env_name is not UNSET:
            field_dict["env_name"] = env_name
        if file_name is not UNSET:
            field_dict["file_name"] = file_name
        if description is not UNSET:
            field_dict["description"] = description
        if allowed_project_ids is not UNSET:
            field_dict["allowed_project_ids"] = allowed_project_ids

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        scope = CreateSecretRequestScope(d.pop("scope"))




        name = d.pop("name")

        type_ = CreateSecretRequestType(d.pop("type"))




        value = d.pop("value")

        project_id = d.pop("project_id", UNSET)

        env_name = d.pop("env_name", UNSET)

        file_name = d.pop("file_name", UNSET)

        description = d.pop("description", UNSET)

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        create_secret_request = cls(
            scope=scope,
            name=name,
            type_=type_,
            value=value,
            project_id=project_id,
            env_name=env_name,
            file_name=file_name,
            description=description,
            allowed_project_ids=allowed_project_ids,
        )


        create_secret_request.additional_properties = d
        return create_secret_request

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
