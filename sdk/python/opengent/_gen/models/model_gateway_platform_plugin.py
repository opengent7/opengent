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

from ..models.model_gateway_platform_plugin_integrity import (
  ModelGatewayPlatformPluginIntegrity,
)
from ..models.model_gateway_platform_plugin_platform_status import (
  ModelGatewayPlatformPluginPlatformStatus,
)
from ..models.model_gateway_platform_plugin_plugin_key import (
  ModelGatewayPlatformPluginPluginKey,
)
from ..models.model_gateway_platform_plugin_tenant_default_status import (
  ModelGatewayPlatformPluginTenantDefaultStatus,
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

        Example:
            {'allow_dedicated_management': False, 'compatibility': {'known_issues': [{'code': 'upstream_error_text_logged',
                'summary': 'On upstream errors New API writes the upstream error message and non-JSON error bodies to its own
                stdout; no setting turns it off. Prompts and replies are not written.'}, {'code':
                'messages_stream_missing_stop', 'summary': "On an OpenAI channel whose upstream reports usage in a chunk with
                non-empty choices after finish_reason, New API's Chat-to-Messages stream conversion ends without message_stop:
                with conversion=backend a streaming Messages client's reply is recorded as a broken stream (upstream_stream,
                partial usage). Use conversion=opengent for Messages clients on such channels."}, {'code':
                'responses_continuation_unsupported', 'summary': 'New API passes store and previous_response_id through on
                OpenAI channels but picks the channel per request: with several channels for a model a continuation can reach
                another channel (channel affinity only by prompt_cache_key, 1 hour, in memory; a disabled channel is replaced).
                OpenGent records no continuation bindings for this plugin: continuing a reply gets CONTINUATION_EXPIRED; clients
                send the full input.'}], 'locked_versions': [{'commit': '633b4c5b190d', 'image': 'calciumion/new-
                api:v1.0.0-rc.44@sha256:67bf271602177ff31bbb4b34f20d5f33003d3108514bd23412cff66498c05a84', 'version':
                'v1.0.0-rc.44'}], 'source': {'license': 'AGPL-3.0', 'upstream': 'QuantumNous/new-api'}, 'verified_at':
                '2026-10-25', 'verified_capabilities': ['inference', 'health', 'models', 'quota.read', 'usage.read',
                'usage.reconcile', 'pricing.read', 'accounts.read', 'routes.read', 'tokens.issue']}, 'dedicated_connections': 0,
                'id': 'mgp_00000000000000000000000003', 'integrity': 'verified', 'manifest': {'backend_compatibility_ref':
                'compatibility/new-api.json', 'backend_versions': ['v1.0.0-rc.44'], 'capabilities': ['inference', 'health',
                'models', 'quota.read', 'usage.read', 'usage.reconcile', 'pricing.read', 'accounts.read', 'routes.read',
                'tokens.issue'], 'capability_tiers': {'accounts.read': 'dedicated', 'pricing.read': 'self', 'quota.read':
                'inference', 'routes.read': 'self', 'routes.write': 'dedicated', 'tokens.issue': 'self', 'usage.read': 'self',
                'usage.reconcile': 'self'}, 'connection_mode': 'external_service', 'contract_version': 'og-model-gateway-
                plugin-v1', 'credential_purposes': ['backend_inference', 'backend_management'], 'optional_capabilities':
                ['routes.write'], 'plugin_key': 'new-api', 'plugin_kind': 'external_connector', 'sha256':
                'sha256:ff717dfe9d54a3b15c007681a47f777f48a2b3e90daa05eb767ce8719a58720e', 'supported_protocols': ['chat',
                'responses', 'anthropic'], 'version': '1.4.2'}, 'platform_status': 'allowed', 'plugin_key': 'new-api',
                'tenant_default_status': 'enabled', 'tenants_using_default': 12, 'tenants_with_connections': 3, 'updated_at':
                '2026-10-25T08:00:00Z'}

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
            tenant_default_status (Union[Unset, ModelGatewayPlatformPluginTenantDefaultStatus]): 租户没有设置过时插件的状态（出厂时自有内核
                `enabled`、外部 connector `disabled`）
            tenants_using_default (Union[Unset, int]): 没有为该插件写过设置、取 `tenant_default_status` 的租户数（修改默认值会影响它们）
            allow_dedicated_management (Union[Unset, bool]): 是否允许该插件的连接使用专属后端级别（`dedicated`）的管理（默认否）
            dedicated_connections (Union[Unset, int]): 申请了 `dedicated` 级别的连接数（禁止后它们失去该级别）
            integrity (Union[Unset, ModelGatewayPlatformPluginIntegrity]): manifest 摘要校验（同租户视图）；`digest_mismatch` 时
                `manifest.sha256` 是本进程计算的摘要
            built_digest (Union[Unset, str]): `digest_mismatch` 时构建期记录的摘要（没有记录时省略）
     """

    id: str
    plugin_key: ModelGatewayPlatformPluginPluginKey
    manifest: 'ModelGatewayPluginManifest'
    compatibility: 'ModelGatewayPluginCompatibility'
    platform_status: ModelGatewayPlatformPluginPlatformStatus
    tenants_with_connections: int
    updated_at: datetime.datetime
    tenant_default_status: Union[Unset, ModelGatewayPlatformPluginTenantDefaultStatus] = UNSET
    tenants_using_default: Union[Unset, int] = UNSET
    allow_dedicated_management: Union[Unset, bool] = UNSET
    dedicated_connections: Union[Unset, int] = UNSET
    integrity: Union[Unset, ModelGatewayPlatformPluginIntegrity] = UNSET
    built_digest: Union[Unset, str] = UNSET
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

        tenant_default_status: Union[Unset, str] = UNSET
        if not isinstance(self.tenant_default_status, Unset):
            tenant_default_status = self.tenant_default_status.value


        tenants_using_default = self.tenants_using_default

        allow_dedicated_management = self.allow_dedicated_management

        dedicated_connections = self.dedicated_connections

        integrity: Union[Unset, str] = UNSET
        if not isinstance(self.integrity, Unset):
            integrity = self.integrity.value


        built_digest = self.built_digest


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
        if tenant_default_status is not UNSET:
            field_dict["tenant_default_status"] = tenant_default_status
        if tenants_using_default is not UNSET:
            field_dict["tenants_using_default"] = tenants_using_default
        if allow_dedicated_management is not UNSET:
            field_dict["allow_dedicated_management"] = allow_dedicated_management
        if dedicated_connections is not UNSET:
            field_dict["dedicated_connections"] = dedicated_connections
        if integrity is not UNSET:
            field_dict["integrity"] = integrity
        if built_digest is not UNSET:
            field_dict["built_digest"] = built_digest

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




        _tenant_default_status = d.pop("tenant_default_status", UNSET)
        tenant_default_status: Union[Unset, ModelGatewayPlatformPluginTenantDefaultStatus]
        if isinstance(_tenant_default_status,  Unset):
            tenant_default_status = UNSET
        else:
            tenant_default_status = ModelGatewayPlatformPluginTenantDefaultStatus(_tenant_default_status)




        tenants_using_default = d.pop("tenants_using_default", UNSET)

        allow_dedicated_management = d.pop("allow_dedicated_management", UNSET)

        dedicated_connections = d.pop("dedicated_connections", UNSET)

        _integrity = d.pop("integrity", UNSET)
        integrity: Union[Unset, ModelGatewayPlatformPluginIntegrity]
        if isinstance(_integrity,  Unset):
            integrity = UNSET
        else:
            integrity = ModelGatewayPlatformPluginIntegrity(_integrity)




        built_digest = d.pop("built_digest", UNSET)

        model_gateway_platform_plugin = cls(
            id=id,
            plugin_key=plugin_key,
            manifest=manifest,
            compatibility=compatibility,
            platform_status=platform_status,
            tenants_with_connections=tenants_with_connections,
            updated_at=updated_at,
            tenant_default_status=tenant_default_status,
            tenants_using_default=tenants_using_default,
            allow_dedicated_management=allow_dedicated_management,
            dedicated_connections=dedicated_connections,
            integrity=integrity,
            built_digest=built_digest,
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
