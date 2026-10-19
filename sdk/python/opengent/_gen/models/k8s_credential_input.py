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

from ..models.k8s_credential_input_kind import K8SCredentialInputKind
from ..types import UNSET, Unset

T = TypeVar("T", bound="K8SCredentialInput")



@_attrs_define
class K8SCredentialInput:
    """ 
        Attributes:
            kind (K8SCredentialInputKind):
            kubeconfig (Union[Unset, str]): `kind=kubeconfig` 时必填
            api_server (Union[Unset, str]): `kind=token` 时必填，https:// 地址
            ca_pem (Union[Unset, str]):
            token (Union[Unset, str]):
            insecure_skip_tls_verify (Union[Unset, bool]): 只在平台以开发模式运行时允许 Default: False.
     """

    kind: K8SCredentialInputKind
    kubeconfig: Union[Unset, str] = UNSET
    api_server: Union[Unset, str] = UNSET
    ca_pem: Union[Unset, str] = UNSET
    token: Union[Unset, str] = UNSET
    insecure_skip_tls_verify: Union[Unset, bool] = False
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        kind = self.kind.value

        kubeconfig = self.kubeconfig

        api_server = self.api_server

        ca_pem = self.ca_pem

        token = self.token

        insecure_skip_tls_verify = self.insecure_skip_tls_verify


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "kind": kind,
        })
        if kubeconfig is not UNSET:
            field_dict["kubeconfig"] = kubeconfig
        if api_server is not UNSET:
            field_dict["api_server"] = api_server
        if ca_pem is not UNSET:
            field_dict["ca_pem"] = ca_pem
        if token is not UNSET:
            field_dict["token"] = token
        if insecure_skip_tls_verify is not UNSET:
            field_dict["insecure_skip_tls_verify"] = insecure_skip_tls_verify

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        kind = K8SCredentialInputKind(d.pop("kind"))




        kubeconfig = d.pop("kubeconfig", UNSET)

        api_server = d.pop("api_server", UNSET)

        ca_pem = d.pop("ca_pem", UNSET)

        token = d.pop("token", UNSET)

        insecure_skip_tls_verify = d.pop("insecure_skip_tls_verify", UNSET)

        k8s_credential_input = cls(
            kind=kind,
            kubeconfig=kubeconfig,
            api_server=api_server,
            ca_pem=ca_pem,
            token=token,
            insecure_skip_tls_verify=insecure_skip_tls_verify,
        )


        k8s_credential_input.additional_properties = d
        return k8s_credential_input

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
