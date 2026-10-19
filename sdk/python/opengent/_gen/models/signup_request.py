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

from ..models.signup_request_locale import SignupRequestLocale
from ..types import UNSET, Unset

T = TypeVar("T", bound="SignupRequest")



@_attrs_define
class SignupRequest:
    """ 
        Attributes:
            email (str):
            name (str):
            password (str):
            tenant_name (str):
            tenant_slug (str):
            locale (Union[Unset, SignupRequestLocale]):
     """

    email: str
    name: str
    password: str
    tenant_name: str
    tenant_slug: str
    locale: Union[Unset, SignupRequestLocale] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        email = self.email

        name = self.name

        password = self.password

        tenant_name = self.tenant_name

        tenant_slug = self.tenant_slug

        locale: Union[Unset, str] = UNSET
        if not isinstance(self.locale, Unset):
            locale = self.locale.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "email": email,
            "name": name,
            "password": password,
            "tenant_name": tenant_name,
            "tenant_slug": tenant_slug,
        })
        if locale is not UNSET:
            field_dict["locale"] = locale

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        email = d.pop("email")

        name = d.pop("name")

        password = d.pop("password")

        tenant_name = d.pop("tenant_name")

        tenant_slug = d.pop("tenant_slug")

        _locale = d.pop("locale", UNSET)
        locale: Union[Unset, SignupRequestLocale]
        if isinstance(_locale,  Unset):
            locale = UNSET
        else:
            locale = SignupRequestLocale(_locale)




        signup_request = cls(
            email=email,
            name=name,
            password=password,
            tenant_name=tenant_name,
            tenant_slug=tenant_slug,
            locale=locale,
        )


        signup_request.additional_properties = d
        return signup_request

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
