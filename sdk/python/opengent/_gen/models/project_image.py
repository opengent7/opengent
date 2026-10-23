from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..models.project_image_scope import ProjectImageScope
from ..types import UNSET, Unset

T = TypeVar("T", bound="ProjectImage")



@_attrs_define
class ProjectImage:
    """ 
        Attributes:
            id (str):
            key (str):
            name (str):
            description (str):
            scope (ProjectImageScope):
            published_revision (int):
     """

    id: str
    key: str
    name: str
    description: str
    scope: ProjectImageScope
    published_revision: int
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        key = self.key

        name = self.name

        description = self.description

        scope = self.scope.value

        published_revision = self.published_revision


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "key": key,
            "name": name,
            "description": description,
            "scope": scope,
            "published_revision": published_revision,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        key = d.pop("key")

        name = d.pop("name")

        description = d.pop("description")

        scope = ProjectImageScope(d.pop("scope"))




        published_revision = d.pop("published_revision")

        project_image = cls(
            id=id,
            key=key,
            name=name,
            description=description,
            scope=scope,
            published_revision=published_revision,
        )


        project_image.additional_properties = d
        return project_image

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
