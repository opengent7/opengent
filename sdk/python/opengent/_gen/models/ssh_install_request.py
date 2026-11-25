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

T = TypeVar("T", bound="SSHInstallRequest")



@_attrs_define
class SSHInstallRequest:
    """ 
        Attributes:
            host (str): 主机地址（IP 或域名）
            username (str): 登录用户（root 或有免密 sudo 的用户）
            port (Union[Unset, int]): 省略时为 22。
            private_key (Union[Unset, str]): PEM / OpenSSH 格式私钥（与 password 二选一）；只写不读
            password (Union[Unset, str]): 登录密码（与 private_key 二选一）；只写不读
            host_key_fingerprint (Union[Unset, str]): 主机密钥指纹（`SHA256:...`）；生产模式下首次安装必填，开发模式省略时信任首次连接并记录
            keep_credential (Union[Unset, bool]): 省略时为 `false`。安装完成后保留加密的凭据（重装与升级时使用）
     """

    host: str
    username: str
    port: Union[Unset, int] = UNSET
    private_key: Union[Unset, str] = UNSET
    password: Union[Unset, str] = UNSET
    host_key_fingerprint: Union[Unset, str] = UNSET
    keep_credential: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        host = self.host

        username = self.username

        port = self.port

        private_key = self.private_key

        password = self.password

        host_key_fingerprint = self.host_key_fingerprint

        keep_credential = self.keep_credential


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "host": host,
            "username": username,
        })
        if port is not UNSET:
            field_dict["port"] = port
        if private_key is not UNSET:
            field_dict["private_key"] = private_key
        if password is not UNSET:
            field_dict["password"] = password
        if host_key_fingerprint is not UNSET:
            field_dict["host_key_fingerprint"] = host_key_fingerprint
        if keep_credential is not UNSET:
            field_dict["keep_credential"] = keep_credential

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        host = d.pop("host")

        username = d.pop("username")

        port = d.pop("port", UNSET)

        private_key = d.pop("private_key", UNSET)

        password = d.pop("password", UNSET)

        host_key_fingerprint = d.pop("host_key_fingerprint", UNSET)

        keep_credential = d.pop("keep_credential", UNSET)

        ssh_install_request = cls(
            host=host,
            username=username,
            port=port,
            private_key=private_key,
            password=password,
            host_key_fingerprint=host_key_fingerprint,
            keep_credential=keep_credential,
        )


        ssh_install_request.additional_properties = d
        return ssh_install_request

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
