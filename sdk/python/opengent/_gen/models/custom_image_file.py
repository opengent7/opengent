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

from ..types import UNSET, Unset

T = TypeVar("T", bound="CustomImageFile")



@_attrs_define
class CustomImageFile:
    """ 
        Attributes:
            path (str): 镜像内的绝对路径；不能写入平台组件、用户条目与挂载点
            content (str): 文本内容（全部文件合计 ≤ 1 MiB；疑似密钥会被拒绝）
            mode (Union[Unset, str]): 八进制模式（缺省 0644），不允许 setuid / setgid / sticky 位 Example: 0644.
     """

    path: str
    content: str
    mode: Union[Unset, str] = UNSET





    def to_dict(self) -> dict[str, Any]:
        path = self.path

        content = self.content

        mode = self.mode


        field_dict: dict[str, Any] = {}

        field_dict.update({
            "path": path,
            "content": content,
        })
        if mode is not UNSET:
            field_dict["mode"] = mode

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        path = d.pop("path")

        content = d.pop("content")

        mode = d.pop("mode", UNSET)

        custom_image_file = cls(
            path=path,
            content=content,
            mode=mode,
        )

        return custom_image_file

