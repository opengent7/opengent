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

from ..models.model_gateway_platform_plugin_platform_status import (
  ModelGatewayPlatformPluginPlatformStatus,
)
from ..models.model_gateway_platform_plugin_plugin_key import (
  ModelGatewayPlatformPluginPluginKey,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_plugin_compatibility import (
    ModelGatewayPluginCompatibility,
  )
  from ..models.model_gateway_plugin_manifest import ModelGatewayPluginManifest





T = TypeVar("T", bound="ModelGatewayPlatformPlugin")



@_attrs_define
class ModelGatewayPlatformPlugin:
    """ 插件的平台视图（超级管理员）。

        Attributes:
            id (str):
            plugin_key (ModelGatewayPlatformPluginPluginKey):
            manifest (ModelGatewayPluginManifest): 插件 manifest（plan-model-gateway-plugins.md §6.1）。`sha256` 是
                manifest（该字段置空）与兼容性记录的规范 JSON 的 SHA-256，构建期生成、启动时校验。
            compatibility (ModelGatewayPluginCompatibility): 插件的兼容性记录（manifest 的
                `backend_compatibility_ref`）：来源、锁定的后端版本、已验证能力与已知情况。
            platform_status (ModelGatewayPlatformPluginPlatformStatus):
            tenants_with_connections (int): 有该插件连接的租户数
            updated_at (datetime.datetime):
     """

    id: str
    plugin_key: ModelGatewayPlatformPluginPluginKey
    manifest: 'ModelGatewayPluginManifest'
    compatibility: 'ModelGatewayPluginCompatibility'
    platform_status: ModelGatewayPlatformPluginPlatformStatus
    tenants_with_connections: int
    updated_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_plugin_compatibility import (
          ModelGatewayPluginCompatibility,
        )
        from ..models.model_gateway_plugin_manifest import ModelGatewayPluginManifest
        id = self.id

        plugin_key = self.plugin_key.value

        manifest = self.manifest.to_dict()

        compatibility = self.compatibility.to_dict()

        platform_status = self.platform_status.value

        tenants_with_connections = self.tenants_with_connections

        updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "plugin_key": plugin_key,
            "manifest": manifest,
            "compatibility": compatibility,
            "platform_status": platform_status,
            "tenants_with_connections": tenants_with_connections,
            "updated_at": updated_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_plugin_compatibility import (
          ModelGatewayPluginCompatibility,
        )
        from ..models.model_gateway_plugin_manifest import ModelGatewayPluginManifest
        d = dict(src_dict)
        id = d.pop("id")

        plugin_key = ModelGatewayPlatformPluginPluginKey(d.pop("plugin_key"))




        manifest = ModelGatewayPluginManifest.from_dict(d.pop("manifest"))




        compatibility = ModelGatewayPluginCompatibility.from_dict(d.pop("compatibility"))




        platform_status = ModelGatewayPlatformPluginPlatformStatus(d.pop("platform_status"))




        tenants_with_connections = d.pop("tenants_with_connections")

        updated_at = isoparse(d.pop("updated_at"))




        model_gateway_platform_plugin = cls(
            id=id,
            plugin_key=plugin_key,
            manifest=manifest,
            compatibility=compatibility,
            platform_status=platform_status,
            tenants_with_connections=tenants_with_connections,
            updated_at=updated_at,
        )


        model_gateway_platform_plugin.additional_properties = d
        return model_gateway_platform_plugin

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
