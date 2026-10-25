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

from ..models.fetch_agent_artifacts_request_platforms_item import (
    FetchAgentArtifactsRequestPlatformsItem,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="FetchAgentArtifactsRequest")



@_attrs_define
class FetchAgentArtifactsRequest:
    """ 
        Attributes:
            platforms (Union[Unset, list[FetchAgentArtifactsRequestPlatformsItem]]): 要拉取的平台，省略时为全部平台
            force (Union[Unset, bool]): 已就绪或正在拉取的平台也重新拉取
     """

    platforms: Union[Unset, list[FetchAgentArtifactsRequestPlatformsItem]] = UNSET
    force: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        platforms: Union[Unset, list[str]] = UNSET
        if not isinstance(self.platforms, Unset):
            platforms = []
            for platforms_item_data in self.platforms:
                platforms_item = platforms_item_data.value
                platforms.append(platforms_item)



        force = self.force


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if platforms is not UNSET:
            field_dict["platforms"] = platforms
        if force is not UNSET:
            field_dict["force"] = force

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        platforms = []
        _platforms = d.pop("platforms", UNSET)
        for platforms_item_data in (_platforms or []):
            platforms_item = FetchAgentArtifactsRequestPlatformsItem(platforms_item_data)



            platforms.append(platforms_item)


        force = d.pop("force", UNSET)

        fetch_agent_artifacts_request = cls(
            platforms=platforms,
            force=force,
        )


        fetch_agent_artifacts_request.additional_properties = d
        return fetch_agent_artifacts_request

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
