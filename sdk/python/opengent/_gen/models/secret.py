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
    Union,
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.secret_scope import SecretScope
from ..models.secret_type import SecretType
from ..types import UNSET, Unset

T = TypeVar("T", bound="Secret")



@_attrs_define
class Secret:
    """ 
        Attributes:
            id (str):
            scope (SecretScope):
            name (str):
            type_ (SecretType):
            env_name (str): `env` 类型注入的环境变量名
            file_name (str): 实例内 `/run/opengent/secrets/` 下的文件名
            description (str):
            allowed_project_ids (list[str]): 租户级密钥可用的项目；空表示全部项目
            last4 (str):
            created_by (str):
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            project_id (Union[Unset, str]): 项目级密钥所属项目
            owner_id (Union[Unset, str]): 成员级密钥的所有者
     """

    id: str
    scope: SecretScope
    name: str
    type_: SecretType
    env_name: str
    file_name: str
    description: str
    allowed_project_ids: list[str]
    last4: str
    created_by: str
    created_at: datetime.datetime
    updated_at: datetime.datetime
    project_id: Union[Unset, str] = UNSET
    owner_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        scope = self.scope.value

        name = self.name

        type_ = self.type_.value

        env_name = self.env_name

        file_name = self.file_name

        description = self.description

        allowed_project_ids = self.allowed_project_ids



        last4 = self.last4

        created_by = self.created_by

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        project_id = self.project_id

        owner_id = self.owner_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "scope": scope,
            "name": name,
            "type": type_,
            "env_name": env_name,
            "file_name": file_name,
            "description": description,
            "allowed_project_ids": allowed_project_ids,
            "last4": last4,
            "created_by": created_by,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if owner_id is not UNSET:
            field_dict["owner_id"] = owner_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        scope = SecretScope(d.pop("scope"))




        name = d.pop("name")

        type_ = SecretType(d.pop("type"))




        env_name = d.pop("env_name")

        file_name = d.pop("file_name")

        description = d.pop("description")

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids"))


        last4 = d.pop("last4")

        created_by = d.pop("created_by")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        project_id = d.pop("project_id", UNSET)

        owner_id = d.pop("owner_id", UNSET)

        secret = cls(
            id=id,
            scope=scope,
            name=name,
            type_=type_,
            env_name=env_name,
            file_name=file_name,
            description=description,
            allowed_project_ids=allowed_project_ids,
            last4=last4,
            created_by=created_by,
            created_at=created_at,
            updated_at=updated_at,
            project_id=project_id,
            owner_id=owner_id,
        )


        secret.additional_properties = d
        return secret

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
