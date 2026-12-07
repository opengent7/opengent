from collections.abc import Mapping
from typing import (
  TYPE_CHECKING,
  Any,
  BinaryIO,
  Generator,
  Optional,
  TextIO,
  TypeVar,
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.custom_image_spec import CustomImageSpec





T = TypeVar("T", bound="CreateCustomImageRevisionRequest")



@_attrs_define
class CreateCustomImageRevisionRequest:
    """ 
        Attributes:
            spec (CustomImageSpec): 自定义镜像的结构化规范 v1（D-081）。平台按固定顺序渲染 Dockerfile：files → 环境变量脚本 → apt → npm → pip → run →
                平台封口（USER / ENTRYPOINT）。`env` 与 `path_prepend` 写入 `/etc/profile.d/50-opengent-image.sh`（登录 shell 可见）。
     """

    spec: 'CustomImageSpec'





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_spec import CustomImageSpec
        spec = self.spec.to_dict()


        field_dict: dict[str, Any] = {}

        field_dict.update({
            "spec": spec,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_spec import CustomImageSpec
        d = dict(src_dict)
        spec = CustomImageSpec.from_dict(d.pop("spec"))




        if d:
            raise ValueError(f"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}")

        create_custom_image_revision_request = cls(
            spec=spec,
        )

        return create_custom_image_revision_request

