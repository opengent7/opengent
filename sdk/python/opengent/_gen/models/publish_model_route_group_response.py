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
  from ..models.model_route_group import ModelRouteGroup
  from ..models.model_route_revision import ModelRouteRevision





T = TypeVar("T", bound="PublishModelRouteGroupResponse")



@_attrs_define
class PublishModelRouteGroupResponse:
    """ 
        Attributes:
            route_group (ModelRouteGroup):
            revision (ModelRouteRevision): 路由组的不可变发布版本（完整的策略与成员快照，不含凭据）
     """

    route_group: 'ModelRouteGroup'
    revision: 'ModelRouteRevision'
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_route_group import ModelRouteGroup
        from ..models.model_route_revision import ModelRouteRevision
        route_group = self.route_group.to_dict()

        revision = self.revision.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "route_group": route_group,
            "revision": revision,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_route_group import ModelRouteGroup
        from ..models.model_route_revision import ModelRouteRevision
        d = dict(src_dict)
        route_group = ModelRouteGroup.from_dict(d.pop("route_group"))




        revision = ModelRouteRevision.from_dict(d.pop("revision"))




        publish_model_route_group_response = cls(
            route_group=route_group,
            revision=revision,
        )


        publish_model_route_group_response.additional_properties = d
        return publish_model_route_group_response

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
