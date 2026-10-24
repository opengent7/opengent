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

from ..models.relay_settings_cert_renewal import RelaySettingsCertRenewal
from ..models.relay_settings_platform_entry_chooser import (
    RelaySettingsPlatformEntryChooser,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="RelaySettings")



@_attrs_define
class RelaySettings:
    """ 公网中继的平台开关（确认事项 34/53、49）。读取时未保存或无法识别的取值按默认值。

        Attributes:
            platform_entry_chooser (RelaySettingsPlatformEntryChooser): 谁可以为沙箱目标选择平台入口（`platform_entry`） Default:
                RelaySettingsPlatformEntryChooser.TENANT_ADMIN.
            cert_renewal (RelaySettingsCertRenewal): 中继证书在线续期是否需要超级管理员批准 Default: RelaySettingsCertRenewal.AUTO.
            relay_available (Union[Unset, bool]): 部署是否配置了公网中继地址（`tunnel.relay_entry`）
     """

    platform_entry_chooser: RelaySettingsPlatformEntryChooser = RelaySettingsPlatformEntryChooser.TENANT_ADMIN
    cert_renewal: RelaySettingsCertRenewal = RelaySettingsCertRenewal.AUTO
    relay_available: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        platform_entry_chooser = self.platform_entry_chooser.value

        cert_renewal = self.cert_renewal.value

        relay_available = self.relay_available


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "platform_entry_chooser": platform_entry_chooser,
            "cert_renewal": cert_renewal,
        })
        if relay_available is not UNSET:
            field_dict["relay_available"] = relay_available

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        platform_entry_chooser = RelaySettingsPlatformEntryChooser(d.pop("platform_entry_chooser"))




        cert_renewal = RelaySettingsCertRenewal(d.pop("cert_renewal"))




        relay_available = d.pop("relay_available", UNSET)

        relay_settings = cls(
            platform_entry_chooser=platform_entry_chooser,
            cert_renewal=cert_renewal,
            relay_available=relay_available,
        )


        relay_settings.additional_properties = d
        return relay_settings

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
