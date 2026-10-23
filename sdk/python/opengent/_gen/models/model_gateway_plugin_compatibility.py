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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_plugin_known_issue import ModelGatewayPluginKnownIssue
  from ..models.model_gateway_plugin_locked_version import (
    ModelGatewayPluginLockedVersion,
  )
  from ..models.model_gateway_plugin_source import ModelGatewayPluginSource





T = TypeVar("T", bound="ModelGatewayPluginCompatibility")



@_attrs_define
class ModelGatewayPluginCompatibility:
    """ 插件的兼容性记录（manifest 的 `backend_compatibility_ref`）：来源、锁定的后端版本、已验证能力与已知情况。

        Attributes:
            source (ModelGatewayPluginSource): 插件代码（自有内核为 Magpie 上游与 fork 的提交）或外部后端的来源与许可证。
            locked_versions (list['ModelGatewayPluginLockedVersion']): 外部 connector 已验证的后端版本（其他版本未经验证）；自有内核为空
            verified_capabilities (list[str]):
            known_issues (list['ModelGatewayPluginKnownIssue']):
            verified_at (str): 最近一次验收的日期（YYYY-MM-DD）
     """

    source: 'ModelGatewayPluginSource'
    locked_versions: list['ModelGatewayPluginLockedVersion']
    verified_capabilities: list[str]
    known_issues: list['ModelGatewayPluginKnownIssue']
    verified_at: str
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_plugin_known_issue import (
          ModelGatewayPluginKnownIssue,
        )
        from ..models.model_gateway_plugin_locked_version import (
          ModelGatewayPluginLockedVersion,
        )
        from ..models.model_gateway_plugin_source import ModelGatewayPluginSource
        source = self.source.to_dict()

        locked_versions = []
        for locked_versions_item_data in self.locked_versions:
            locked_versions_item = locked_versions_item_data.to_dict()
            locked_versions.append(locked_versions_item)



        verified_capabilities = self.verified_capabilities



        known_issues = []
        for known_issues_item_data in self.known_issues:
            known_issues_item = known_issues_item_data.to_dict()
            known_issues.append(known_issues_item)



        verified_at = self.verified_at


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "source": source,
            "locked_versions": locked_versions,
            "verified_capabilities": verified_capabilities,
            "known_issues": known_issues,
            "verified_at": verified_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_plugin_known_issue import (
          ModelGatewayPluginKnownIssue,
        )
        from ..models.model_gateway_plugin_locked_version import (
          ModelGatewayPluginLockedVersion,
        )
        from ..models.model_gateway_plugin_source import ModelGatewayPluginSource
        d = dict(src_dict)
        source = ModelGatewayPluginSource.from_dict(d.pop("source"))




        locked_versions = []
        _locked_versions = d.pop("locked_versions")
        for locked_versions_item_data in (_locked_versions):
            locked_versions_item = ModelGatewayPluginLockedVersion.from_dict(locked_versions_item_data)



            locked_versions.append(locked_versions_item)


        verified_capabilities = cast(list[str], d.pop("verified_capabilities"))


        known_issues = []
        _known_issues = d.pop("known_issues")
        for known_issues_item_data in (_known_issues):
            known_issues_item = ModelGatewayPluginKnownIssue.from_dict(known_issues_item_data)



            known_issues.append(known_issues_item)


        verified_at = d.pop("verified_at")

        model_gateway_plugin_compatibility = cls(
            source=source,
            locked_versions=locked_versions,
            verified_capabilities=verified_capabilities,
            known_issues=known_issues,
            verified_at=verified_at,
        )


        model_gateway_plugin_compatibility.additional_properties = d
        return model_gateway_plugin_compatibility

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
