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
  from ..models.custom_image_spec_violation import CustomImageSpecViolation





T = TypeVar("T", bound="RenderCustomImageSpecResult")



@_attrs_define
class RenderCustomImageSpecResult:
    """ 
        Attributes:
            valid (bool):
            violations (list['CustomImageSpecViolation']):
            dockerfile (str): 渲染出的 Dockerfile；规范无效时为空
            profile_script (str): 写入 /etc/profile.d/50-opengent-image.sh 的脚本；没有 env 与 path_prepend 时为空
            spec_hash (str):
     """

    valid: bool
    violations: list['CustomImageSpecViolation']
    dockerfile: str
    profile_script: str
    spec_hash: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_spec_violation import CustomImageSpecViolation
        valid = self.valid

        violations = []
        for violations_item_data in self.violations:
            violations_item = violations_item_data.to_dict()
            violations.append(violations_item)



        dockerfile = self.dockerfile

        profile_script = self.profile_script

        spec_hash = self.spec_hash


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "valid": valid,
            "violations": violations,
            "dockerfile": dockerfile,
            "profile_script": profile_script,
            "spec_hash": spec_hash,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_spec_violation import CustomImageSpecViolation
        d = dict(src_dict)
        valid = d.pop("valid")

        violations = []
        _violations = d.pop("violations")
        for violations_item_data in (_violations):
            violations_item = CustomImageSpecViolation.from_dict(violations_item_data)



            violations.append(violations_item)


        dockerfile = d.pop("dockerfile")

        profile_script = d.pop("profile_script")

        spec_hash = d.pop("spec_hash")

        render_custom_image_spec_result = cls(
            valid=valid,
            violations=violations,
            dockerfile=dockerfile,
            profile_script=profile_script,
            spec_hash=spec_hash,
        )


        render_custom_image_spec_result.additional_properties = d
        return render_custom_image_spec_result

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
