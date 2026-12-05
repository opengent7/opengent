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
  from ..models.custom_image_spec import CustomImageSpec





T = TypeVar("T", bound="CreateCustomImageRequest")



@_attrs_define
class CreateCustomImageRequest:
    """ 
        Attributes:
            key (str):
            name (str):
            spec (CustomImageSpec): 自定义镜像的结构化规范 v1（D-081）。平台按固定顺序渲染 Dockerfile：files → 环境变量脚本 → apt → npm → pip → run →
                平台封口（USER / ENTRYPOINT）。`env` 与 `path_prepend` 写入 `/etc/profile.d/50-opengent-image.sh`（登录 shell 可见）。
            description (Union[Unset, str]):
            project_id (Union[Unset, str]): 指定时为该项目的项目自用镜像
            allowed_project_ids (Union[Unset, list[str]]):
            auto_rebuild (Union[Unset, bool]): 缺省为 true
     """

    key: str
    name: str
    spec: 'CustomImageSpec'
    description: Union[Unset, str] = UNSET
    project_id: Union[Unset, str] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    auto_rebuild: Union[Unset, bool] = UNSET





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_spec import CustomImageSpec
        key = self.key

        name = self.name

        spec = self.spec.to_dict()

        description = self.description

        project_id = self.project_id

        allowed_project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_project_ids, Unset):
            allowed_project_ids = self.allowed_project_ids



        auto_rebuild = self.auto_rebuild


        field_dict: dict[str, Any] = {}

        field_dict.update({
            "key": key,
            "name": name,
            "spec": spec,
        })
        if description is not UNSET:
            field_dict["description"] = description
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if allowed_project_ids is not UNSET:
            field_dict["allowed_project_ids"] = allowed_project_ids
        if auto_rebuild is not UNSET:
            field_dict["auto_rebuild"] = auto_rebuild

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_spec import CustomImageSpec
        d = dict(src_dict)
        key = d.pop("key")

        name = d.pop("name")

        spec = CustomImageSpec.from_dict(d.pop("spec"))




        description = d.pop("description", UNSET)

        project_id = d.pop("project_id", UNSET)

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        auto_rebuild = d.pop("auto_rebuild", UNSET)

        if d:
            raise ValueError(f"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}")

        create_custom_image_request = cls(
            key=key,
            name=name,
            spec=spec,
            description=description,
            project_id=project_id,
            allowed_project_ids=allowed_project_ids,
            auto_rebuild=auto_rebuild,
        )

        return create_custom_image_request

