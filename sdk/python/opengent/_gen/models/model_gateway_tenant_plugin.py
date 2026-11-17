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

from ..models.model_gateway_tenant_plugin_default_status import (
  ModelGatewayTenantPluginDefaultStatus,
)
from ..models.model_gateway_tenant_plugin_integrity import (
  ModelGatewayTenantPluginIntegrity,
)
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

        Example:
            {'allow_dedicated_management': False, 'available': True, 'capabilities': [{'capability': 'inference', 'status':
                'supported'}, {'capability': 'health', 'status': 'supported'}, {'capability': 'models', 'status': 'supported'},
                {'capability': 'quota.read', 'status': 'supported'}, {'capability': 'usage.read', 'status': 'supported'},
                {'capability': 'usage.reconcile', 'status': 'supported'}, {'capability': 'pricing.read', 'status': 'supported'},
                {'capability': 'accounts.read', 'status': 'supported'}, {'capability': 'routes.read', 'status': 'supported'},
                {'capability': 'tokens.issue', 'status': 'supported'}, {'capability': 'routes.write', 'reason': 'not_verified',
                'status': 'unsupported'}], 'compatibility': {'known_issues': [{'code': 'upstream_error_text_logged', 'summary':
                'On upstream errors New API writes the upstream error message and non-JSON error bodies to its own stdout; no
                setting turns it off. Prompts and replies are not written.'}, {'code': 'messages_stream_missing_stop',
                'summary': "On an OpenAI channel whose upstream reports usage in a chunk with non-empty choices after
                finish_reason, New API's Chat-to-Messages stream conversion ends without message_stop: with conversion=backend a
                streaming Messages client's reply is recorded as a broken stream (upstream_stream, partial usage). Use
                conversion=opengent for Messages clients on such channels."}, {'code': 'responses_continuation_unsupported',
                'summary': 'New API passes store and previous_response_id through on OpenAI channels but picks the channel per
                request: with several channels for a model a continuation can reach another channel (channel affinity only by
                prompt_cache_key, 1 hour, in memory; a disabled channel is replaced). OpenGent records no continuation bindings
                for this plugin: continuing a reply gets CONTINUATION_EXPIRED; clients send the full input.'}],
                'locked_versions': [{'commit': '633b4c5b190d', 'image': 'calciumion/new-
                api:v1.0.0-rc.44@sha256:67bf271602177ff31bbb4b34f20d5f33003d3108514bd23412cff66498c05a84', 'version':
                'v1.0.0-rc.44'}], 'source': {'license': 'AGPL-3.0', 'upstream': 'QuantumNous/new-api'}, 'verified_at':
                '2026-10-25', 'verified_capabilities': ['inference', 'health', 'models', 'quota.read', 'usage.read',
                'usage.reconcile', 'pricing.read', 'accounts.read', 'routes.read', 'tokens.issue']}, 'connection_count': 1,
                'default_status': 'enabled', 'id': 'mgp_00000000000000000000000003', 'integrity': 'verified', 'manifest':
                {'backend_compatibility_ref': 'compatibility/new-api.json', 'backend_versions': ['v1.0.0-rc.44'],
                'capabilities': ['inference', 'health', 'models', 'quota.read', 'usage.read', 'usage.reconcile', 'pricing.read',
                'accounts.read', 'routes.read', 'tokens.issue'], 'capability_tiers': {'accounts.read': 'dedicated',
                'pricing.read': 'self', 'quota.read': 'inference', 'routes.read': 'self', 'routes.write': 'dedicated',
                'tokens.issue': 'self', 'usage.read': 'self', 'usage.reconcile': 'self'}, 'connection_mode': 'external_service',
                'contract_version': 'og-model-gateway-plugin-v1', 'credential_purposes': ['backend_inference',
                'backend_management'], 'optional_capabilities': ['routes.write'], 'plugin_key': 'new-api', 'plugin_kind':
                'external_connector', 'sha256': 'sha256:ff717dfe9d54a3b15c007681a47f777f48a2b3e90daa05eb767ce8719a58720e',
                'supported_protocols': ['chat', 'responses', 'anthropic'], 'version': '1.4.2'}, 'platform_status': 'allowed',
                'plugin_key': 'new-api', 'status': 'enabled', 'status_source': 'tenant', 'updated_at': '2026-10-25T08:00:00Z'}

        Attributes:
            id (str):  Example: mgp_00000000000000000000000002.
            plugin_key (ModelGatewayTenantPluginPluginKey):
            manifest (ModelGatewayPluginManifest): 插件 manifest（plan-model-gateway-plugins.md §6.1）。`sha256` 是
                manifest（该字段置空）与兼容性记录的规范 JSON 的 SHA-256，构建期生成、启动时校验。
            compatibility (ModelGatewayPluginCompatibility): 插件的兼容性记录（manifest 的
                `backend_compatibility_ref`）：来源、锁定的后端版本、已验证能力与已知情况。
            platform_status (ModelGatewayTenantPluginPlatformStatus):
            status (ModelGatewayTenantPluginStatus): 本租户的启用状态（没有设置过时为默认值）
            status_source (ModelGatewayTenantPluginStatusSource): `default` 表示租户没有设置过，取
                `default_status`（平台给出的租户默认值：出厂时自有内核启用，外部 connector 停用）
            available (bool): 平台允许、摘要校验通过且本租户启用：新请求可以经过该插件、可以新建 / 修改它的连接
            capabilities (list['ModelGatewayPluginCapability']):
            connection_count (int): 本租户该插件的连接数（停用时保留）
            default_status (Union[Unset, ModelGatewayTenantPluginDefaultStatus]): 平台给出的租户默认值（超级管理员可以按插件修改，D-084 第 91 项）
            integrity (Union[Unset, ModelGatewayTenantPluginIntegrity]): manifest 摘要校验：`digest_mismatch` 只在部署配置
                `model_gateway.plugin_digest_mismatch=disable_plugin` 时出现，表示控制面
                启动时该插件的摘要与构建期记录不一致，插件对所有租户停用（D-084 第 92 项）
            unavailable_reason (Union[Unset, ModelGatewayTenantPluginUnavailableReason]):
            allow_dedicated_management (Union[Unset, bool]): 平台是否允许该插件的连接使用专属后端级别（`dedicated`）的管理（超级管理员按插件设置，默认否）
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
    default_status: Union[Unset, ModelGatewayTenantPluginDefaultStatus] = UNSET
    integrity: Union[Unset, ModelGatewayTenantPluginIntegrity] = UNSET
    unavailable_reason: Union[Unset, ModelGatewayTenantPluginUnavailableReason] = UNSET
    allow_dedicated_management: Union[Unset, bool] = UNSET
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

        default_status: Union[Unset, str] = UNSET
        if not isinstance(self.default_status, Unset):
            default_status = self.default_status.value


        integrity: Union[Unset, str] = UNSET
        if not isinstance(self.integrity, Unset):
            integrity = self.integrity.value


        unavailable_reason: Union[Unset, str] = UNSET
        if not isinstance(self.unavailable_reason, Unset):
            unavailable_reason = self.unavailable_reason.value


        allow_dedicated_management = self.allow_dedicated_management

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
        if default_status is not UNSET:
            field_dict["default_status"] = default_status
        if integrity is not UNSET:
            field_dict["integrity"] = integrity
        if unavailable_reason is not UNSET:
            field_dict["unavailable_reason"] = unavailable_reason
        if allow_dedicated_management is not UNSET:
            field_dict["allow_dedicated_management"] = allow_dedicated_management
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

        _default_status = d.pop("default_status", UNSET)
        default_status: Union[Unset, ModelGatewayTenantPluginDefaultStatus]
        if isinstance(_default_status,  Unset):
            default_status = UNSET
        else:
            default_status = ModelGatewayTenantPluginDefaultStatus(_default_status)




        _integrity = d.pop("integrity", UNSET)
        integrity: Union[Unset, ModelGatewayTenantPluginIntegrity]
        if isinstance(_integrity,  Unset):
            integrity = UNSET
        else:
            integrity = ModelGatewayTenantPluginIntegrity(_integrity)




        _unavailable_reason = d.pop("unavailable_reason", UNSET)
        unavailable_reason: Union[Unset, ModelGatewayTenantPluginUnavailableReason]
        if isinstance(_unavailable_reason,  Unset):
            unavailable_reason = UNSET
        else:
            unavailable_reason = ModelGatewayTenantPluginUnavailableReason(_unavailable_reason)




        allow_dedicated_management = d.pop("allow_dedicated_management", UNSET)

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
            default_status=default_status,
            integrity=integrity,
            unavailable_reason=unavailable_reason,
            allow_dedicated_management=allow_dedicated_management,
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
