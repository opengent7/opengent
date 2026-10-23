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
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.project_image_list_effective_default_source import (
    ProjectImageListEffectiveDefaultSource,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ProjectImageListEffectiveDefault")



@_attrs_define
class ProjectImageListEffectiveDefault:
    """ 
        Attributes:
            source (ProjectImageListEffectiveDefaultSource):
            custom_image_id (Union[Unset, str]): 省略表示平台标准镜像
     """

    source: ProjectImageListEffectiveDefaultSource
    custom_image_id: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        source = self.source.value

        custom_image_id = self.custom_image_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "source": source,
        })
        if custom_image_id is not UNSET:
            field_dict["custom_image_id"] = custom_image_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        source = ProjectImageListEffectiveDefaultSource(d.pop("source"))




        custom_image_id = d.pop("custom_image_id", UNSET)

        project_image_list_effective_default = cls(
            source=source,
            custom_image_id=custom_image_id,
        )


        project_image_list_effective_default.additional_properties = d
        return project_image_list_effective_default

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
