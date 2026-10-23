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

from ..models.model_gateway_tenant_plugin_platform_status import (
  ModelGatewayTenantPluginPlatformStatus,
)
from ..models.model_gateway_tenant_plugin_plugin_key import (
  ModelGatewayTenantPluginPluginKey,
)
from ..models.model_gateway_tenant_plugin_status import ModelGatewayTenantPluginStatus
from ..models.model_gateway_tenant_plugin_status_source import (
  ModelGatewayTenantPluginStatusSource,
)
from ..models.model_gateway_tenant_plugin_unavailable_reason import (
  ModelGatewayTenantPluginUnavailableReason,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_plugin_capability import ModelGatewayPluginCapability
  from ..models.model_gateway_plugin_compatibility import (
    ModelGatewayPluginCompatibility,
  )
  from ..models.model_gateway_plugin_manifest import ModelGatewayPluginManifest





T = TypeVar("T", bound="ModelGatewayTenantPlugin")



@_attrs_define
class ModelGatewayTenantPlugin:
    """ 插件的租户视图。

        Attributes:
            id (str):  Example: mgp_00000000000000000000000002.
            plugin_key (ModelGatewayTenantPluginPluginKey):
            manifest (ModelGatewayPluginManifest): 插件 manifest（plan-model-gateway-plugins.md §6.1）。`sha256` 是
                manifest（该字段置空）与兼容性记录的规范 JSON 的 SHA-256，构建期生成、启动时校验。
            compatibility (ModelGatewayPluginCompatibility): 插件的兼容性记录（manifest 的
                `backend_compatibility_ref`）：来源、锁定的后端版本、已验证能力与已知情况。
            platform_status (ModelGatewayTenantPluginPlatformStatus):
            status (ModelGatewayTenantPluginStatus): 本租户的启用状态（没有设置过时为默认值）
            status_source (ModelGatewayTenantPluginStatusSource): `default` 表示租户没有设置过（自有内核默认启用，外部 connector 默认停用）
            available (bool): 平台允许且本租户启用：新请求可以经过该插件、可以新建 / 修改它的连接
            capabilities (list['ModelGatewayPluginCapability']):
            connection_count (int): 本租户该插件的连接数（停用时保留）
            unavailable_reason (Union[Unset, ModelGatewayTenantPluginUnavailableReason]):
            updated_at (Union[Unset, datetime.datetime]): 本租户最近一次设置的时间；没有设置过时省略
     """

    id: str
    plugin_key: ModelGatewayTenantPluginPluginKey
    manifest: 'ModelGatewayPluginManifest'
    compatibility: 'ModelGatewayPluginCompatibility'
    platform_status: ModelGatewayTenantPluginPlatformStatus
    status: ModelGatewayTenantPluginStatus
    status_source: ModelGatewayTenantPluginStatusSource
    available: bool
    capabilities: list['ModelGatewayPluginCapability']
    connection_count: int
    unavailable_reason: Union[Unset, ModelGatewayTenantPluginUnavailableReason] = UNSET
    updated_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_plugin_capability import (
          ModelGatewayPluginCapability,
        )
        from ..models.model_gateway_plugin_compatibility import (
          ModelGatewayPluginCompatibility,
        )
        from ..models.model_gateway_plugin_manifest import ModelGatewayPluginManifest
        id = self.id

        plugin_key = self.plugin_key.value

        manifest = self.manifest.to_dict()

        compatibility = self.compatibility.to_dict()

        platform_status = self.platform_status.value

        status = self.status.value

        status_source = self.status_source.value

        available = self.available

        capabilities = []
        for capabilities_item_data in self.capabilities:
            capabilities_item = capabilities_item_data.to_dict()
            capabilities.append(capabilities_item)



        connection_count = self.connection_count

        unavailable_reason: Union[Unset, str] = UNSET
        if not isinstance(self.unavailable_reason, Unset):
            unavailable_reason = self.unavailable_reason.value


        updated_at: Union[Unset, str] = UNSET
        if not isinstance(self.updated_at, Unset):
            updated_at = self.updated_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "plugin_key": plugin_key,
            "manifest": manifest,
            "compatibility": compatibility,
            "platform_status": platform_status,
            "status": status,
            "status_source": status_source,
            "available": available,
            "capabilities": capabilities,
            "connection_count": connection_count,
        })
        if unavailable_reason is not UNSET:
            field_dict["unavailable_reason"] = unavailable_reason
        if updated_at is not UNSET:
            field_dict["updated_at"] = updated_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_plugin_capability import (
          ModelGatewayPluginCapability,
        )
        from ..models.model_gateway_plugin_compatibility import (
          ModelGatewayPluginCompatibility,
        )
        from ..models.model_gateway_plugin_manifest import ModelGatewayPluginManifest
        d = dict(src_dict)
        id = d.pop("id")

        plugin_key = ModelGatewayTenantPluginPluginKey(d.pop("plugin_key"))




        manifest = ModelGatewayPluginManifest.from_dict(d.pop("manifest"))




        compatibility = ModelGatewayPluginCompatibility.from_dict(d.pop("compatibility"))




        platform_status = ModelGatewayTenantPluginPlatformStatus(d.pop("platform_status"))




        status = ModelGatewayTenantPluginStatus(d.pop("status"))




        status_source = ModelGatewayTenantPluginStatusSource(d.pop("status_source"))




        available = d.pop("available")

        capabilities = []
        _capabilities = d.pop("capabilities")
        for capabilities_item_data in (_capabilities):
            capabilities_item = ModelGatewayPluginCapability.from_dict(capabilities_item_data)



            capabilities.append(capabilities_item)


        connection_count = d.pop("connection_count")

        _unavailable_reason = d.pop("unavailable_reason", UNSET)
        unavailable_reason: Union[Unset, ModelGatewayTenantPluginUnavailableReason]
        if isinstance(_unavailable_reason,  Unset):
            unavailable_reason = UNSET
        else:
            unavailable_reason = ModelGatewayTenantPluginUnavailableReason(_unavailable_reason)




        _updated_at = d.pop("updated_at", UNSET)
        updated_at: Union[Unset, datetime.datetime]
        if isinstance(_updated_at,  Unset):
            updated_at = UNSET
        else:
            updated_at = isoparse(_updated_at)




        model_gateway_tenant_plugin = cls(
            id=id,
            plugin_key=plugin_key,
            manifest=manifest,
            compatibility=compatibility,
            platform_status=platform_status,
            status=status,
            status_source=status_source,
            available=available,
            capabilities=capabilities,
            connection_count=connection_count,
            unavailable_reason=unavailable_reason,
            updated_at=updated_at,
        )


        model_gateway_tenant_plugin.additional_properties = d
        return model_gateway_tenant_plugin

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
