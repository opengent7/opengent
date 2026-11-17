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

from ..models.k8s_credential_kind import K8SCredentialKind
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.k8s_credential_check import K8SCredentialCheck





T = TypeVar("T", bound="K8SCredential")



@_attrs_define
class K8SCredential:
    """ 
        Example:
            {'kind': 'token', 'api_server': 'https://203.0.113.10:6443', 'token_last4': 'x7Kq', 'insecure_skip_tls_verify':
                False, 'check': {'ok': True, 'reachable': True, 'version': 'v1.31.2', 'missing': [], 'storage_classes': ['local-
                path'], 'runtime_classes': [], 'warnings': [{'code': 'custom_image_pull_secret', 'message': '集群内的隧道组件没有写入镜像拉取
                Secret og-registry 的权限，使用自定义镜像的实例在该集群上会启动失败。请重新执行该集群的 RBAC 清单（kubectl apply -f）。'}], 'checked_at':
                '2026-10-18T08:00:00Z'}, 'updated_at': '2026-10-18T08:00:00Z'}

        Attributes:
            kind (K8SCredentialKind):
            api_server (str):
            token_last4 (str):
            insecure_skip_tls_verify (bool):
            check (K8SCredentialCheck):
            updated_at (datetime.datetime):
     """

    kind: K8SCredentialKind
    api_server: str
    token_last4: str
    insecure_skip_tls_verify: bool
    check: 'K8SCredentialCheck'
    updated_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.k8s_credential_check import K8SCredentialCheck
        kind = self.kind.value

        api_server = self.api_server

        token_last4 = self.token_last4

        insecure_skip_tls_verify = self.insecure_skip_tls_verify

        check = self.check.to_dict()

        updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "kind": kind,
            "api_server": api_server,
            "token_last4": token_last4,
            "insecure_skip_tls_verify": insecure_skip_tls_verify,
            "check": check,
            "updated_at": updated_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.k8s_credential_check import K8SCredentialCheck
        d = dict(src_dict)
        kind = K8SCredentialKind(d.pop("kind"))




        api_server = d.pop("api_server")

        token_last4 = d.pop("token_last4")

        insecure_skip_tls_verify = d.pop("insecure_skip_tls_verify")

        check = K8SCredentialCheck.from_dict(d.pop("check"))




        updated_at = isoparse(d.pop("updated_at"))




        k8s_credential = cls(
            kind=kind,
            api_server=api_server,
            token_last4=token_last4,
            insecure_skip_tls_verify=insecure_skip_tls_verify,
            check=check,
            updated_at=updated_at,
        )


        k8s_credential.additional_properties = d
        return k8s_credential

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
