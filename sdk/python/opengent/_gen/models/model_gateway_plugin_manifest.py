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

from ..models.model_gateway_plugin_manifest_connection_mode import (
  ModelGatewayPluginManifestConnectionMode,
)
from ..models.model_gateway_plugin_manifest_plugin_key import (
  ModelGatewayPluginManifestPluginKey,
)
from ..models.model_gateway_plugin_manifest_plugin_kind import (
  ModelGatewayPluginManifestPluginKind,
)
from ..models.model_gateway_plugin_manifest_supported_protocols_item import (
  ModelGatewayPluginManifestSupportedProtocolsItem,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_plugin_manifest_capability_tiers import (
    ModelGatewayPluginManifestCapabilityTiers,
  )





T = TypeVar("T", bound="ModelGatewayPluginManifest")



@_attrs_define
class ModelGatewayPluginManifest:
    """ 插件 manifest（plan-model-gateway-plugins.md §6.1）。`sha256` 是 manifest（该字段置空）与兼容性记录的规范 JSON 的 SHA-256，构建期生成、启动时校验。

        Attributes:
            plugin_key (ModelGatewayPluginManifestPluginKey):
            version (str):
            plugin_kind (ModelGatewayPluginManifestPluginKind): `native` 为一方内置（随平台编译发布），`external_connector` 为外部服务（由运维方部署）
            contract_version (str):
            sha256 (str):
            connection_mode (ModelGatewayPluginManifestConnectionMode):
            capabilities (list[str]): 声明并在当前版本可用的能力
            optional_capabilities (list[str]): 声明但尚未实现或验收的能力（unsupported）
            credential_purposes (list[str]):
            supported_protocols (list[ModelGatewayPluginManifestSupportedProtocolsItem]):
            backend_compatibility_ref (str):
            backend_versions (list[str]): 外部 connector 锁定的后端版本；自有内核为空
            capability_tiers (Union[Unset, ModelGatewayPluginManifestCapabilityTiers]): 外部 connector 每项管理能力需要的级别（plan
                §6.1.1）；不在其中的管理能力该后端不提供
     """

    plugin_key: ModelGatewayPluginManifestPluginKey
    version: str
    plugin_kind: ModelGatewayPluginManifestPluginKind
    contract_version: str
    sha256: str
    connection_mode: ModelGatewayPluginManifestConnectionMode
    capabilities: list[str]
    optional_capabilities: list[str]
    credential_purposes: list[str]
    supported_protocols: list[ModelGatewayPluginManifestSupportedProtocolsItem]
    backend_compatibility_ref: str
    backend_versions: list[str]
    capability_tiers: Union[Unset, 'ModelGatewayPluginManifestCapabilityTiers'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_plugin_manifest_capability_tiers import (
          ModelGatewayPluginManifestCapabilityTiers,
        )
        plugin_key = self.plugin_key.value

        version = self.version

        plugin_kind = self.plugin_kind.value

        contract_version = self.contract_version

        sha256 = self.sha256

        connection_mode = self.connection_mode.value

        capabilities = self.capabilities



        optional_capabilities = self.optional_capabilities



        credential_purposes = self.credential_purposes



        supported_protocols = []
        for supported_protocols_item_data in self.supported_protocols:
            supported_protocols_item = supported_protocols_item_data.value
            supported_protocols.append(supported_protocols_item)



        backend_compatibility_ref = self.backend_compatibility_ref

        backend_versions = self.backend_versions



        capability_tiers: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.capability_tiers, Unset):
            capability_tiers = self.capability_tiers.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "plugin_key": plugin_key,
            "version": version,
            "plugin_kind": plugin_kind,
            "contract_version": contract_version,
            "sha256": sha256,
            "connection_mode": connection_mode,
            "capabilities": capabilities,
            "optional_capabilities": optional_capabilities,
            "credential_purposes": credential_purposes,
            "supported_protocols": supported_protocols,
            "backend_compatibility_ref": backend_compatibility_ref,
            "backend_versions": backend_versions,
        })
        if capability_tiers is not UNSET:
            field_dict["capability_tiers"] = capability_tiers

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_plugin_manifest_capability_tiers import (
          ModelGatewayPluginManifestCapabilityTiers,
        )
        d = dict(src_dict)
        plugin_key = ModelGatewayPluginManifestPluginKey(d.pop("plugin_key"))




        version = d.pop("version")

        plugin_kind = ModelGatewayPluginManifestPluginKind(d.pop("plugin_kind"))




        contract_version = d.pop("contract_version")

        sha256 = d.pop("sha256")

        connection_mode = ModelGatewayPluginManifestConnectionMode(d.pop("connection_mode"))




        capabilities = cast(list[str], d.pop("capabilities"))


        optional_capabilities = cast(list[str], d.pop("optional_capabilities"))


        credential_purposes = cast(list[str], d.pop("credential_purposes"))


        supported_protocols = []
        _supported_protocols = d.pop("supported_protocols")
        for supported_protocols_item_data in (_supported_protocols):
            supported_protocols_item = ModelGatewayPluginManifestSupportedProtocolsItem(supported_protocols_item_data)



            supported_protocols.append(supported_protocols_item)


        backend_compatibility_ref = d.pop("backend_compatibility_ref")

        backend_versions = cast(list[str], d.pop("backend_versions"))


        _capability_tiers = d.pop("capability_tiers", UNSET)
        capability_tiers: Union[Unset, ModelGatewayPluginManifestCapabilityTiers]
        if isinstance(_capability_tiers,  Unset):
            capability_tiers = UNSET
        else:
            capability_tiers = ModelGatewayPluginManifestCapabilityTiers.from_dict(_capability_tiers)




        model_gateway_plugin_manifest = cls(
            plugin_key=plugin_key,
            version=version,
            plugin_kind=plugin_kind,
            contract_version=contract_version,
            sha256=sha256,
            connection_mode=connection_mode,
            capabilities=capabilities,
            optional_capabilities=optional_capabilities,
            credential_purposes=credential_purposes,
            supported_protocols=supported_protocols,
            backend_compatibility_ref=backend_compatibility_ref,
            backend_versions=backend_versions,
            capability_tiers=capability_tiers,
        )


        model_gateway_plugin_manifest.additional_properties = d
        return model_gateway_plugin_manifest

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
