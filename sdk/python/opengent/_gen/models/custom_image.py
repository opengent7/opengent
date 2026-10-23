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

from ..models.custom_image_scope import CustomImageScope
from ..models.custom_image_status import CustomImageStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.custom_image_verification import CustomImageVerification





T = TypeVar("T", bound="CustomImage")



@_attrs_define
class CustomImage:
    """ 
        Attributes:
            id (str):
            key (str): 租户内唯一，小写字母、数字与连字符
            name (str):
            description (str):
            scope (CustomImageScope):
            status (CustomImageStatus):
            latest_revision (int):
            pending_revisions (int): 待审批的修订数
            auto_rebuild (bool): 新 Runtime 版本发布时是否自动重建
            allowed_project_ids (list[str]): 租户公用镜像的可用项目，空数组表示全部项目
            verification (CustomImageVerification): 在线验证使用的项目、所有者与实例规格（所有者必须是该项目的成员；规格缺省为项目默认规格）；空对象表示未设置。
                没有设置时，项目自用镜像用该项目与构建的发起人验证，租户公用镜像跳过在线验证（只做构建机上的结构检查与冒烟）。
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            project_id (Union[Unset, str]): 项目自用镜像所属的项目；租户公用镜像省略
            published_revision (Union[Unset, int]): 已发布的修订号；尚未发布时省略
            created_by (Union[Unset, str]):
     """

    id: str
    key: str
    name: str
    description: str
    scope: CustomImageScope
    status: CustomImageStatus
    latest_revision: int
    pending_revisions: int
    auto_rebuild: bool
    allowed_project_ids: list[str]
    verification: 'CustomImageVerification'
    created_at: datetime.datetime
    updated_at: datetime.datetime
    project_id: Union[Unset, str] = UNSET
    published_revision: Union[Unset, int] = UNSET
    created_by: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_verification import CustomImageVerification
        id = self.id

        key = self.key

        name = self.name

        description = self.description

        scope = self.scope.value

        status = self.status.value

        latest_revision = self.latest_revision

        pending_revisions = self.pending_revisions

        auto_rebuild = self.auto_rebuild

        allowed_project_ids = self.allowed_project_ids



        verification = self.verification.to_dict()

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        project_id = self.project_id

        published_revision = self.published_revision

        created_by = self.created_by


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "key": key,
            "name": name,
            "description": description,
            "scope": scope,
            "status": status,
            "latest_revision": latest_revision,
            "pending_revisions": pending_revisions,
            "auto_rebuild": auto_rebuild,
            "allowed_project_ids": allowed_project_ids,
            "verification": verification,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if published_revision is not UNSET:
            field_dict["published_revision"] = published_revision
        if created_by is not UNSET:
            field_dict["created_by"] = created_by

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_verification import CustomImageVerification
        d = dict(src_dict)
        id = d.pop("id")

        key = d.pop("key")

        name = d.pop("name")

        description = d.pop("description")

        scope = CustomImageScope(d.pop("scope"))




        status = CustomImageStatus(d.pop("status"))




        latest_revision = d.pop("latest_revision")

        pending_revisions = d.pop("pending_revisions")

        auto_rebuild = d.pop("auto_rebuild")

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids"))


        verification = CustomImageVerification.from_dict(d.pop("verification"))




        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        project_id = d.pop("project_id", UNSET)

        published_revision = d.pop("published_revision", UNSET)

        created_by = d.pop("created_by", UNSET)

        custom_image = cls(
            id=id,
            key=key,
            name=name,
            description=description,
            scope=scope,
            status=status,
            latest_revision=latest_revision,
            pending_revisions=pending_revisions,
            auto_rebuild=auto_rebuild,
            allowed_project_ids=allowed_project_ids,
            verification=verification,
            created_at=created_at,
            updated_at=updated_at,
            project_id=project_id,
            published_revision=published_revision,
            created_by=created_by,
        )


        custom_image.additional_properties = d
        return custom_image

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
