import datetime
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
from dateutil.parser import isoparse

from ..types import UNSET, Unset

T = TypeVar("T", bound="RegistrationToken")



@_attrs_define
class RegistrationToken:
    """ 
        Attributes:
            token (str):
            expires_at (datetime.datetime):
            install_command (str): 一次性的安装命令（令牌从临时文件读取，不出现在进程参数中）。`docker` 机器为 Node Agent 安装脚本；`kubernetes` 机器为
                `helm upgrade --install opengent-operator … --namespace opengent-system`，需在能访问目标集群的终端执行。
     """

    token: str
    expires_at: datetime.datetime
    install_command: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        token = self.token

        expires_at = self.expires_at.isoformat()

        install_command = self.install_command


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "token": token,
            "expires_at": expires_at,
            "install_command": install_command,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        token = d.pop("token")

        expires_at = isoparse(d.pop("expires_at"))




        install_command = d.pop("install_command")

        registration_token = cls(
            token=token,
            expires_at=expires_at,
            install_command=install_command,
        )


        registration_token.additional_properties = d
        return registration_token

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
