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

from ..models.custom_image_revision_approval_status import (
  CustomImageRevisionApprovalStatus,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.custom_image_spec import CustomImageSpec





T = TypeVar("T", bound="CustomImageRevision")



@_attrs_define
class CustomImageRevision:
    """ 
        Attributes:
            custom_image_id (str):
            revision (int):
            spec (CustomImageSpec): 自定义镜像的结构化规范 v1（D-081）。平台按固定顺序渲染 Dockerfile：files → 环境变量脚本 → apt → npm → pip → run →
                平台封口（USER / ENTRYPOINT）。`env` 与 `path_prepend` 写入 `/etc/profile.d/50-opengent-image.sh`（登录 shell 可见）。
            spec_hash (str): 规范化规范的 SHA-256
            dockerfile (str): 平台渲染的 Dockerfile（只读）
            approval_status (CustomImageRevisionApprovalStatus):
            reject_reason (str):
            created_at (datetime.datetime):
            reviewed_by (Union[Unset, str]):
            reviewed_at (Union[Unset, datetime.datetime]):
            created_by (Union[Unset, str]):
     """

    custom_image_id: str
    revision: int
    spec: 'CustomImageSpec'
    spec_hash: str
    dockerfile: str
    approval_status: CustomImageRevisionApprovalStatus
    reject_reason: str
    created_at: datetime.datetime
    reviewed_by: Union[Unset, str] = UNSET
    reviewed_at: Union[Unset, datetime.datetime] = UNSET
    created_by: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_spec import CustomImageSpec
        custom_image_id = self.custom_image_id

        revision = self.revision

        spec = self.spec.to_dict()

        spec_hash = self.spec_hash

        dockerfile = self.dockerfile

        approval_status = self.approval_status.value

        reject_reason = self.reject_reason

        created_at = self.created_at.isoformat()

        reviewed_by = self.reviewed_by

        reviewed_at: Union[Unset, str] = UNSET
        if not isinstance(self.reviewed_at, Unset):
            reviewed_at = self.reviewed_at.isoformat()

        created_by = self.created_by


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "custom_image_id": custom_image_id,
            "revision": revision,
            "spec": spec,
            "spec_hash": spec_hash,
            "dockerfile": dockerfile,
            "approval_status": approval_status,
            "reject_reason": reject_reason,
            "created_at": created_at,
        })
        if reviewed_by is not UNSET:
            field_dict["reviewed_by"] = reviewed_by
        if reviewed_at is not UNSET:
            field_dict["reviewed_at"] = reviewed_at
        if created_by is not UNSET:
            field_dict["created_by"] = created_by

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_spec import CustomImageSpec
        d = dict(src_dict)
        custom_image_id = d.pop("custom_image_id")

        revision = d.pop("revision")

        spec = CustomImageSpec.from_dict(d.pop("spec"))




        spec_hash = d.pop("spec_hash")

        dockerfile = d.pop("dockerfile")

        approval_status = CustomImageRevisionApprovalStatus(d.pop("approval_status"))




        reject_reason = d.pop("reject_reason")

        created_at = isoparse(d.pop("created_at"))




        reviewed_by = d.pop("reviewed_by", UNSET)

        _reviewed_at = d.pop("reviewed_at", UNSET)
        reviewed_at: Union[Unset, datetime.datetime]
        if isinstance(_reviewed_at,  Unset):
            reviewed_at = UNSET
        else:
            reviewed_at = isoparse(_reviewed_at)




        created_by = d.pop("created_by", UNSET)

        custom_image_revision = cls(
            custom_image_id=custom_image_id,
            revision=revision,
            spec=spec,
            spec_hash=spec_hash,
            dockerfile=dockerfile,
            approval_status=approval_status,
            reject_reason=reject_reason,
            created_at=created_at,
            reviewed_by=reviewed_by,
            reviewed_at=reviewed_at,
            created_by=created_by,
        )


        custom_image_revision.additional_properties = d
        return custom_image_revision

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
