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

from ..models.project_my_role import ProjectMyRole
from ..models.project_status import ProjectStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="Project")



@_attrs_define
class Project:
    """ 
        Attributes:
            id (str):
            slug (str):
            name (str):
            description (str):
            status (ProjectStatus):
            created_at (datetime.datetime):
            member_count (int): 项目成员数
            instance_count (int): 项目实例数，不含已清除的实例
            my_role (Union[Unset, ProjectMyRole]): 调用者在该项目中的角色（项目列表与详情返回）；不是项目成员（例如只以租户管理员身份可见）时缺省。Admin Web
                据此决定项目管理员可见的项目（需求文档 §10.1）。
     """

    id: str
    slug: str
    name: str
    description: str
    status: ProjectStatus
    created_at: datetime.datetime
    member_count: int
    instance_count: int
    my_role: Union[Unset, ProjectMyRole] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        slug = self.slug

        name = self.name

        description = self.description

        status = self.status.value

        created_at = self.created_at.isoformat()

        member_count = self.member_count

        instance_count = self.instance_count

        my_role: Union[Unset, str] = UNSET
        if not isinstance(self.my_role, Unset):
            my_role = self.my_role.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "slug": slug,
            "name": name,
            "description": description,
            "status": status,
            "created_at": created_at,
            "member_count": member_count,
            "instance_count": instance_count,
        })
        if my_role is not UNSET:
            field_dict["my_role"] = my_role

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        slug = d.pop("slug")

        name = d.pop("name")

        description = d.pop("description")

        status = ProjectStatus(d.pop("status"))




        created_at = isoparse(d.pop("created_at"))




        member_count = d.pop("member_count")

        instance_count = d.pop("instance_count")

        _my_role = d.pop("my_role", UNSET)
        my_role: Union[Unset, ProjectMyRole]
        if isinstance(_my_role,  Unset):
            my_role = UNSET
        else:
            my_role = ProjectMyRole(_my_role)




        project = cls(
            id=id,
            slug=slug,
            name=name,
            description=description,
            status=status,
            created_at=created_at,
            member_count=member_count,
            instance_count=instance_count,
            my_role=my_role,
        )


        project.additional_properties = d
        return project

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
