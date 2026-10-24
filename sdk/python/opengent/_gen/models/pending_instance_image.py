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

T = TypeVar("T", bound="PendingInstanceImage")



@_attrs_define
class PendingInstanceImage:
    """ 待生效的镜像变更（`:upgrade` 换镜像、镜像发布新修订、Runtime 被拉黑时回退到标准镜像），下次启动时生效；没有时省略。
    自定义镜像在目标 Runtime 版本上还没有可用构建时保留当前版本与镜像，变更继续待生效。

        Attributes:
            custom_image_id (Union[None, str]): 目标自定义镜像；null 表示换回平台标准镜像
            when_idle (Union[Unset, bool]): 修订以 `when_idle` 发布（第 78 项）：运行中的实例在构建就绪且空闲时由平台重启生效；省略表示下次启动时生效
     """

    custom_image_id: Union[None, str]
    when_idle: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        custom_image_id: Union[None, str]
        custom_image_id = self.custom_image_id

        when_idle = self.when_idle


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "custom_image_id": custom_image_id,
        })
        if when_idle is not UNSET:
            field_dict["when_idle"] = when_idle

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        def _parse_custom_image_id(data: object) -> Union[None, str]:
            if data is None:
                return data
            return cast(Union[None, str], data)

        custom_image_id = _parse_custom_image_id(d.pop("custom_image_id"))


        when_idle = d.pop("when_idle", UNSET)

        pending_instance_image = cls(
            custom_image_id=custom_image_id,
            when_idle=when_idle,
        )


        pending_instance_image.additional_properties = d
        return pending_instance_image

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
