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

from ..models.publish_custom_image_request_rollout import (
    PublishCustomImageRequestRollout,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="PublishCustomImageRequest")



@_attrs_define
class PublishCustomImageRequest:
    """ 
        Attributes:
            revision (int):
            rollout (Union[Unset, PublishCustomImageRequestRollout]): 使用该镜像的实例换到新构建的方式（省略时取租户镜像策略 `revision_rollout`，第 78 项）
     """

    revision: int
    rollout: Union[Unset, PublishCustomImageRequestRollout] = UNSET





    def to_dict(self) -> dict[str, Any]:
        revision = self.revision

        rollout: Union[Unset, str] = UNSET
        if not isinstance(self.rollout, Unset):
            rollout = self.rollout.value



        field_dict: dict[str, Any] = {}

        field_dict.update({
            "revision": revision,
        })
        if rollout is not UNSET:
            field_dict["rollout"] = rollout

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        revision = d.pop("revision")

        _rollout = d.pop("rollout", UNSET)
        rollout: Union[Unset, PublishCustomImageRequestRollout]
        if isinstance(_rollout,  Unset):
            rollout = UNSET
        else:
            rollout = PublishCustomImageRequestRollout(_rollout)




        if d:
            raise ValueError(f"Unexpected properties for {cls.__name__}: {', '.join(sorted(d))}")

        publish_custom_image_request = cls(
            revision=revision,
            rollout=rollout,
        )

        return publish_custom_image_request

