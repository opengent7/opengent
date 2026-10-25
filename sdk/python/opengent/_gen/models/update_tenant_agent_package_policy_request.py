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

from ..models.update_tenant_agent_package_policy_request_cli_source import (
    UpdateTenantAgentPackagePolicyRequestCliSource,
)
from ..models.update_tenant_agent_package_policy_request_compatible_fallback import (
    UpdateTenantAgentPackagePolicyRequestCompatibleFallback,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="UpdateTenantAgentPackagePolicyRequest")



@_attrs_define
class UpdateTenantAgentPackagePolicyRequest:
    """ 省略的字段不修改。

        Attributes:
            cli_source (Union[Unset, UpdateTenantAgentPackagePolicyRequestCliSource]):
            member_version_choice (Union[Unset, bool]):
            compatible_fallback (Union[Unset, UpdateTenantAgentPackagePolicyRequestCompatibleFallback]):
     """

    cli_source: Union[Unset, UpdateTenantAgentPackagePolicyRequestCliSource] = UNSET
    member_version_choice: Union[Unset, bool] = UNSET
    compatible_fallback: Union[Unset, UpdateTenantAgentPackagePolicyRequestCompatibleFallback] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        cli_source: Union[Unset, str] = UNSET
        if not isinstance(self.cli_source, Unset):
            cli_source = self.cli_source.value


        member_version_choice = self.member_version_choice

        compatible_fallback: Union[Unset, str] = UNSET
        if not isinstance(self.compatible_fallback, Unset):
            compatible_fallback = self.compatible_fallback.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if cli_source is not UNSET:
            field_dict["cli_source"] = cli_source
        if member_version_choice is not UNSET:
            field_dict["member_version_choice"] = member_version_choice
        if compatible_fallback is not UNSET:
            field_dict["compatible_fallback"] = compatible_fallback

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        _cli_source = d.pop("cli_source", UNSET)
        cli_source: Union[Unset, UpdateTenantAgentPackagePolicyRequestCliSource]
        if isinstance(_cli_source,  Unset):
            cli_source = UNSET
        else:
            cli_source = UpdateTenantAgentPackagePolicyRequestCliSource(_cli_source)




        member_version_choice = d.pop("member_version_choice", UNSET)

        _compatible_fallback = d.pop("compatible_fallback", UNSET)
        compatible_fallback: Union[Unset, UpdateTenantAgentPackagePolicyRequestCompatibleFallback]
        if isinstance(_compatible_fallback,  Unset):
            compatible_fallback = UNSET
        else:
            compatible_fallback = UpdateTenantAgentPackagePolicyRequestCompatibleFallback(_compatible_fallback)




        update_tenant_agent_package_policy_request = cls(
            cli_source=cli_source,
            member_version_choice=member_version_choice,
            compatible_fallback=compatible_fallback,
        )


        update_tenant_agent_package_policy_request.additional_properties = d
        return update_tenant_agent_package_policy_request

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
