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

from ..models.system_settings_update_default_locale import (
  SystemSettingsUpdateDefaultLocale,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.branding import Branding
  from ..models.runtime_verification_settings import RuntimeVerificationSettings





T = TypeVar("T", bound="SystemSettingsUpdate")



@_attrs_define
class SystemSettingsUpdate:
    """ 
        Attributes:
            branding (Branding):
            default_locale (SystemSettingsUpdateDefaultLocale):
            default_timezone (str):
            verification (Union[Unset, RuntimeVerificationSettings]): 平台运行验证实例的位置；省略时保留已有配置。owner 必须是可在该项目创建实例的有效成员。
     """

    branding: 'Branding'
    default_locale: SystemSettingsUpdateDefaultLocale
    default_timezone: str
    verification: Union[Unset, 'RuntimeVerificationSettings'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.branding import Branding
        from ..models.runtime_verification_settings import RuntimeVerificationSettings
        branding = self.branding.to_dict()

        default_locale = self.default_locale.value

        default_timezone = self.default_timezone

        verification: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.verification, Unset):
            verification = self.verification.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "branding": branding,
            "default_locale": default_locale,
            "default_timezone": default_timezone,
        })
        if verification is not UNSET:
            field_dict["verification"] = verification

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.branding import Branding
        from ..models.runtime_verification_settings import RuntimeVerificationSettings
        d = dict(src_dict)
        branding = Branding.from_dict(d.pop("branding"))




        default_locale = SystemSettingsUpdateDefaultLocale(d.pop("default_locale"))




        default_timezone = d.pop("default_timezone")

        _verification = d.pop("verification", UNSET)
        verification: Union[Unset, RuntimeVerificationSettings]
        if isinstance(_verification,  Unset):
            verification = UNSET
        else:
            verification = RuntimeVerificationSettings.from_dict(_verification)




        system_settings_update = cls(
            branding=branding,
            default_locale=default_locale,
            default_timezone=default_timezone,
            verification=verification,
        )


        system_settings_update.additional_properties = d
        return system_settings_update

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
