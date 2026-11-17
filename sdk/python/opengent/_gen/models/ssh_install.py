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
    Union,
    cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.ssh_install_auth_method import SSHInstallAuthMethod
from ..models.ssh_install_status import SSHInstallStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="SSHInstall")



@_attrs_define
class SSHInstall:
    r""" 
        Example:
            {'id': 'ssi_01j9z3k6x8q2w5e7r9t1y3u5i7', 'target_id': 'tgt_01j9z3k6x8q2w5e7r9t1y3u5i7', 'host': '203.0.113.10',
                'port': 22, 'username': 'root', 'auth_method': 'private_key', 'status': 'succeeded', 'host_key_fingerprint':
                'SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8', 'keep_credential': False, 'error': '', 'output':
                'preflight ok: systemd, cgroup v2\nnode agent installed and registered\n', 'created_at': '2026-10-25T08:00:00Z',
                'finished_at': '2026-10-25T08:01:30Z'}

        Attributes:
            id (str):
            target_id (str):
            host (str):
            port (int):
            username (str):
            auth_method (SSHInstallAuthMethod):
            status (SSHInstallStatus):
            host_key_fingerprint (str): 连接时记录的主机密钥指纹
            keep_credential (bool):
            error (str):
            output (str): 预检与安装输出的末尾（最多 16 KiB）
            created_at (datetime.datetime):
            finished_at (Union[Unset, datetime.datetime]):
     """

    id: str
    target_id: str
    host: str
    port: int
    username: str
    auth_method: SSHInstallAuthMethod
    status: SSHInstallStatus
    host_key_fingerprint: str
    keep_credential: bool
    error: str
    output: str
    created_at: datetime.datetime
    finished_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        target_id = self.target_id

        host = self.host

        port = self.port

        username = self.username

        auth_method = self.auth_method.value

        status = self.status.value

        host_key_fingerprint = self.host_key_fingerprint

        keep_credential = self.keep_credential

        error = self.error

        output = self.output

        created_at = self.created_at.isoformat()

        finished_at: Union[Unset, str] = UNSET
        if not isinstance(self.finished_at, Unset):
            finished_at = self.finished_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "target_id": target_id,
            "host": host,
            "port": port,
            "username": username,
            "auth_method": auth_method,
            "status": status,
            "host_key_fingerprint": host_key_fingerprint,
            "keep_credential": keep_credential,
            "error": error,
            "output": output,
            "created_at": created_at,
        })
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        target_id = d.pop("target_id")

        host = d.pop("host")

        port = d.pop("port")

        username = d.pop("username")

        auth_method = SSHInstallAuthMethod(d.pop("auth_method"))




        status = SSHInstallStatus(d.pop("status"))




        host_key_fingerprint = d.pop("host_key_fingerprint")

        keep_credential = d.pop("keep_credential")

        error = d.pop("error")

        output = d.pop("output")

        created_at = isoparse(d.pop("created_at"))




        _finished_at = d.pop("finished_at", UNSET)
        finished_at: Union[Unset, datetime.datetime]
        if isinstance(_finished_at,  Unset):
            finished_at = UNSET
        else:
            finished_at = isoparse(_finished_at)




        ssh_install = cls(
            id=id,
            target_id=target_id,
            host=host,
            port=port,
            username=username,
            auth_method=auth_method,
            status=status,
            host_key_fingerprint=host_key_fingerprint,
            keep_credential=keep_credential,
            error=error,
            output=output,
            created_at=created_at,
            finished_at=finished_at,
        )


        ssh_install.additional_properties = d
        return ssh_install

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
