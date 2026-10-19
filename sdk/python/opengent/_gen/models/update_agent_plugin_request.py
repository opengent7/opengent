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

from ..models.update_agent_plugin_request_status import UpdateAgentPluginRequestStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.plugin_secret_ref import PluginSecretRef





T = TypeVar("T", bound="UpdateAgentPluginRequest")



@_attrs_define
class UpdateAgentPluginRequest:
    """ 
        Attributes:
            description (Union[Unset, str]):
            status (Union[Unset, UpdateAgentPluginRequestStatus]):
            secret_refs (Union[Unset, list['PluginSecretRef']]):
     """

    description: Union[Unset, str] = UNSET
    status: Union[Unset, UpdateAgentPluginRequestStatus] = UNSET
    secret_refs: Union[Unset, list['PluginSecretRef']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.plugin_secret_ref import PluginSecretRef
        description = self.description

        status: Union[Unset, str] = UNSET
        if not isinstance(self.status, Unset):
            status = self.status.value


        secret_refs: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.secret_refs, Unset):
            secret_refs = []
            for secret_refs_item_data in self.secret_refs:
                secret_refs_item = secret_refs_item_data.to_dict()
                secret_refs.append(secret_refs_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if description is not UNSET:
            field_dict["description"] = description
        if status is not UNSET:
            field_dict["status"] = status
        if secret_refs is not UNSET:
            field_dict["secret_refs"] = secret_refs

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.plugin_secret_ref import PluginSecretRef
        d = dict(src_dict)
        description = d.pop("description", UNSET)

        _status = d.pop("status", UNSET)
        status: Union[Unset, UpdateAgentPluginRequestStatus]
        if isinstance(_status,  Unset):
            status = UNSET
        else:
            status = UpdateAgentPluginRequestStatus(_status)




        secret_refs = []
        _secret_refs = d.pop("secret_refs", UNSET)
        for secret_refs_item_data in (_secret_refs or []):
            secret_refs_item = PluginSecretRef.from_dict(secret_refs_item_data)



            secret_refs.append(secret_refs_item)


        update_agent_plugin_request = cls(
            description=description,
            status=status,
            secret_refs=secret_refs,
        )


        update_agent_plugin_request.additional_properties = d
        return update_agent_plugin_request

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
