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

from ..models.tenant_update_default_locale import TenantUpdateDefaultLocale
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.maintenance_window import MaintenanceWindow





T = TypeVar("T", bound="TenantUpdate")



@_attrs_define
class TenantUpdate:
    """ 
        Attributes:
            name (Union[Unset, str]):
            default_locale (Union[Unset, TenantUpdateDefaultLocale]):
            default_timezone (Union[Unset, str]):
            maintenance_window (Union['MaintenanceWindow', None, Unset]): 省略时不修改，null 清除窗口
            default_custom_image_id (Union[None, Unset, str]): 租户默认镜像：已发布、未弃用的租户公用镜像（租户管理员）。省略时不修改，null 清除。项目自用镜像、未发布或已弃用的
                镜像返回 `INVALID_ARGUMENT`（`details.reason`），不存在的镜像返回 `NOT_FOUND`。
     """

    name: Union[Unset, str] = UNSET
    default_locale: Union[Unset, TenantUpdateDefaultLocale] = UNSET
    default_timezone: Union[Unset, str] = UNSET
    maintenance_window: Union['MaintenanceWindow', None, Unset] = UNSET
    default_custom_image_id: Union[None, Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.maintenance_window import MaintenanceWindow
        name = self.name

        default_locale: Union[Unset, str] = UNSET
        if not isinstance(self.default_locale, Unset):
            default_locale = self.default_locale.value


        default_timezone = self.default_timezone

        maintenance_window: Union[None, Unset, dict[str, Any]]
        if isinstance(self.maintenance_window, Unset):
            maintenance_window = UNSET
        elif isinstance(self.maintenance_window, MaintenanceWindow):
            maintenance_window = self.maintenance_window.to_dict()
        else:
            maintenance_window = self.maintenance_window

        default_custom_image_id: Union[None, Unset, str]
        if isinstance(self.default_custom_image_id, Unset):
            default_custom_image_id = UNSET
        else:
            default_custom_image_id = self.default_custom_image_id


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if name is not UNSET:
            field_dict["name"] = name
        if default_locale is not UNSET:
            field_dict["default_locale"] = default_locale
        if default_timezone is not UNSET:
            field_dict["default_timezone"] = default_timezone
        if maintenance_window is not UNSET:
            field_dict["maintenance_window"] = maintenance_window
        if default_custom_image_id is not UNSET:
            field_dict["default_custom_image_id"] = default_custom_image_id

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.maintenance_window import MaintenanceWindow
        d = dict(src_dict)
        name = d.pop("name", UNSET)

        _default_locale = d.pop("default_locale", UNSET)
        default_locale: Union[Unset, TenantUpdateDefaultLocale]
        if isinstance(_default_locale,  Unset):
            default_locale = UNSET
        else:
            default_locale = TenantUpdateDefaultLocale(_default_locale)




        default_timezone = d.pop("default_timezone", UNSET)

        def _parse_maintenance_window(data: object) -> Union['MaintenanceWindow', None, Unset]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            try:
                if not isinstance(data, dict):
                    raise TypeError()
                maintenance_window_type_1 = MaintenanceWindow.from_dict(data)



                return maintenance_window_type_1
            except: # noqa: E722
                pass
            return cast(Union['MaintenanceWindow', None, Unset], data)

        maintenance_window = _parse_maintenance_window(d.pop("maintenance_window", UNSET))


        def _parse_default_custom_image_id(data: object) -> Union[None, Unset, str]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(Union[None, Unset, str], data)

        default_custom_image_id = _parse_default_custom_image_id(d.pop("default_custom_image_id", UNSET))


        tenant_update = cls(
            name=name,
            default_locale=default_locale,
            default_timezone=default_timezone,
            maintenance_window=maintenance_window,
            default_custom_image_id=default_custom_image_id,
        )


        tenant_update.additional_properties = d
        return tenant_update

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
