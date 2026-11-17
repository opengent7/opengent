from collections.abc import Mapping
from typing import TYPE_CHECKING, Any, BinaryIO, Generator, Optional, TextIO, TypeVar

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="ConnectResponse")



@_attrs_define
class ConnectResponse:
    """ 
        Example:
            {'environment_url': 'https://ins_01j9z3k6x8q2w5e7r9t1y3u5i7.env.example.com', 'pairing_url':
                'https://ins_01j9z3k6x8q2w5e7r9t1y3u5i7.env.example.com/pair#token=PAIRING', 'pairing_credential': 'PAIRING',
                'expires_at': '2026-10-11T08:05:00Z'}

        Attributes:
            environment_url (str): 实例地址 `{scheme}://{instanceId}.{env_domain}`
            pairing_url (str): T3 的配对链接（凭据在 URL 片段中，不会发送到服务器日志）
            pairing_credential (str): 一次性配对凭据，兑换后失效
            expires_at (str): 配对凭据的过期时间（T3 返回的原值）
     """

    environment_url: str
    pairing_url: str
    pairing_credential: str
    expires_at: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        environment_url = self.environment_url

        pairing_url = self.pairing_url

        pairing_credential = self.pairing_credential

        expires_at = self.expires_at


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "environment_url": environment_url,
            "pairing_url": pairing_url,
            "pairing_credential": pairing_credential,
            "expires_at": expires_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        environment_url = d.pop("environment_url")

        pairing_url = d.pop("pairing_url")

        pairing_credential = d.pop("pairing_credential")

        expires_at = d.pop("expires_at")

        connect_response = cls(
            environment_url=environment_url,
            pairing_url=pairing_url,
            pairing_credential=pairing_credential,
            expires_at=expires_at,
        )


        connect_response.additional_properties = d
        return connect_response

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
