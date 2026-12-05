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

from ..models.model_gateway_preset_region_auth_header import (
    ModelGatewayPresetRegionAuthHeader,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayPresetRegion")



@_attrs_define
class ModelGatewayPresetRegion:
    """ 预设模板的地区或套餐端点选项（如 Coding Plan / Pay as you go、中国区 / 国际区，D-125）。

        Attributes:
            id (str):
            name (str):
            fetch_models (bool):
            chat_base_url (Union[Unset, str]):
            responses_base_url (Union[Unset, str]):
            anthropic_base_url (Union[Unset, str]):
            models_url (Union[Unset, str]):
            auth_header (Union[Unset, ModelGatewayPresetRegionAuthHeader]):
            website_url (Union[Unset, str]):
            keys_url (Union[Unset, str]):
            recommended_models (Union[Unset, list[str]]):
     """

    id: str
    name: str
    fetch_models: bool
    chat_base_url: Union[Unset, str] = UNSET
    responses_base_url: Union[Unset, str] = UNSET
    anthropic_base_url: Union[Unset, str] = UNSET
    models_url: Union[Unset, str] = UNSET
    auth_header: Union[Unset, ModelGatewayPresetRegionAuthHeader] = UNSET
    website_url: Union[Unset, str] = UNSET
    keys_url: Union[Unset, str] = UNSET
    recommended_models: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        name = self.name

        fetch_models = self.fetch_models

        chat_base_url = self.chat_base_url

        responses_base_url = self.responses_base_url

        anthropic_base_url = self.anthropic_base_url

        models_url = self.models_url

        auth_header: Union[Unset, str] = UNSET
        if not isinstance(self.auth_header, Unset):
            auth_header = self.auth_header.value


        website_url = self.website_url

        keys_url = self.keys_url

        recommended_models: Union[Unset, list[str]] = UNSET
        if not isinstance(self.recommended_models, Unset):
            recommended_models = self.recommended_models




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "name": name,
            "fetch_models": fetch_models,
        })
        if chat_base_url is not UNSET:
            field_dict["chat_base_url"] = chat_base_url
        if responses_base_url is not UNSET:
            field_dict["responses_base_url"] = responses_base_url
        if anthropic_base_url is not UNSET:
            field_dict["anthropic_base_url"] = anthropic_base_url
        if models_url is not UNSET:
            field_dict["models_url"] = models_url
        if auth_header is not UNSET:
            field_dict["auth_header"] = auth_header
        if website_url is not UNSET:
            field_dict["website_url"] = website_url
        if keys_url is not UNSET:
            field_dict["keys_url"] = keys_url
        if recommended_models is not UNSET:
            field_dict["recommended_models"] = recommended_models

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        fetch_models = d.pop("fetch_models")

        chat_base_url = d.pop("chat_base_url", UNSET)

        responses_base_url = d.pop("responses_base_url", UNSET)

        anthropic_base_url = d.pop("anthropic_base_url", UNSET)

        models_url = d.pop("models_url", UNSET)

        _auth_header = d.pop("auth_header", UNSET)
        auth_header: Union[Unset, ModelGatewayPresetRegionAuthHeader]
        if isinstance(_auth_header,  Unset):
            auth_header = UNSET
        else:
            auth_header = ModelGatewayPresetRegionAuthHeader(_auth_header)




        website_url = d.pop("website_url", UNSET)

        keys_url = d.pop("keys_url", UNSET)

        recommended_models = cast(list[str], d.pop("recommended_models", UNSET))


        model_gateway_preset_region = cls(
            id=id,
            name=name,
            fetch_models=fetch_models,
            chat_base_url=chat_base_url,
            responses_base_url=responses_base_url,
            anthropic_base_url=anthropic_base_url,
            models_url=models_url,
            auth_header=auth_header,
            website_url=website_url,
            keys_url=keys_url,
            recommended_models=recommended_models,
        )


        model_gateway_preset_region.additional_properties = d
        return model_gateway_preset_region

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
