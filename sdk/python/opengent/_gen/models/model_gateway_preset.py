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

from ..models.model_gateway_preset_auth_header import ModelGatewayPresetAuthHeader
from ..models.model_gateway_preset_base_api import ModelGatewayPresetBaseApi
from ..models.model_gateway_preset_category import ModelGatewayPresetCategory
from ..models.model_gateway_preset_region_label import ModelGatewayPresetRegionLabel
from ..models.model_gateway_preset_upstream_provider import (
  ModelGatewayPresetUpstreamProvider,
)
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_preset_region import ModelGatewayPresetRegion





T = TypeVar("T", bound="ModelGatewayPreset")



@_attrs_define
class ModelGatewayPreset:
    """ 内置自有供应商或聚合中转站预设模板（D-125）；全部端点均经 HTTPS 与非回环红线校验，不含推广参数。

        Attributes:
            id (str):
            name (str):
            category (ModelGatewayPresetCategory):
            upstream_provider (ModelGatewayPresetUpstreamProvider):
            base_api (ModelGatewayPresetBaseApi):
            fetch_models (bool):
            short_name (Union[Unset, str]):
            chat_base_url (Union[Unset, str]):
            responses_base_url (Union[Unset, str]):
            anthropic_base_url (Union[Unset, str]):
            models_url (Union[Unset, str]):
            auth_header (Union[Unset, ModelGatewayPresetAuthHeader]):
            note (Union[Unset, str]):
            website_url (Union[Unset, str]):
            keys_url (Union[Unset, str]):
            region_label (Union[Unset, ModelGatewayPresetRegionLabel]):
            regions (Union[Unset, list['ModelGatewayPresetRegion']]):
            recommended_models (Union[Unset, list[str]]):
     """

    id: str
    name: str
    category: ModelGatewayPresetCategory
    upstream_provider: ModelGatewayPresetUpstreamProvider
    base_api: ModelGatewayPresetBaseApi
    fetch_models: bool
    short_name: Union[Unset, str] = UNSET
    chat_base_url: Union[Unset, str] = UNSET
    responses_base_url: Union[Unset, str] = UNSET
    anthropic_base_url: Union[Unset, str] = UNSET
    models_url: Union[Unset, str] = UNSET
    auth_header: Union[Unset, ModelGatewayPresetAuthHeader] = UNSET
    note: Union[Unset, str] = UNSET
    website_url: Union[Unset, str] = UNSET
    keys_url: Union[Unset, str] = UNSET
    region_label: Union[Unset, ModelGatewayPresetRegionLabel] = UNSET
    regions: Union[Unset, list['ModelGatewayPresetRegion']] = UNSET
    recommended_models: Union[Unset, list[str]] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_preset_region import ModelGatewayPresetRegion
        id = self.id

        name = self.name

        category = self.category.value

        upstream_provider = self.upstream_provider.value

        base_api = self.base_api.value

        fetch_models = self.fetch_models

        short_name = self.short_name

        chat_base_url = self.chat_base_url

        responses_base_url = self.responses_base_url

        anthropic_base_url = self.anthropic_base_url

        models_url = self.models_url

        auth_header: Union[Unset, str] = UNSET
        if not isinstance(self.auth_header, Unset):
            auth_header = self.auth_header.value


        note = self.note

        website_url = self.website_url

        keys_url = self.keys_url

        region_label: Union[Unset, str] = UNSET
        if not isinstance(self.region_label, Unset):
            region_label = self.region_label.value


        regions: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.regions, Unset):
            regions = []
            for regions_item_data in self.regions:
                regions_item = regions_item_data.to_dict()
                regions.append(regions_item)



        recommended_models: Union[Unset, list[str]] = UNSET
        if not isinstance(self.recommended_models, Unset):
            recommended_models = self.recommended_models




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "name": name,
            "category": category,
            "upstream_provider": upstream_provider,
            "base_api": base_api,
            "fetch_models": fetch_models,
        })
        if short_name is not UNSET:
            field_dict["short_name"] = short_name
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
        if note is not UNSET:
            field_dict["note"] = note
        if website_url is not UNSET:
            field_dict["website_url"] = website_url
        if keys_url is not UNSET:
            field_dict["keys_url"] = keys_url
        if region_label is not UNSET:
            field_dict["region_label"] = region_label
        if regions is not UNSET:
            field_dict["regions"] = regions
        if recommended_models is not UNSET:
            field_dict["recommended_models"] = recommended_models

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_preset_region import ModelGatewayPresetRegion
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        category = ModelGatewayPresetCategory(d.pop("category"))




        upstream_provider = ModelGatewayPresetUpstreamProvider(d.pop("upstream_provider"))




        base_api = ModelGatewayPresetBaseApi(d.pop("base_api"))




        fetch_models = d.pop("fetch_models")

        short_name = d.pop("short_name", UNSET)

        chat_base_url = d.pop("chat_base_url", UNSET)

        responses_base_url = d.pop("responses_base_url", UNSET)

        anthropic_base_url = d.pop("anthropic_base_url", UNSET)

        models_url = d.pop("models_url", UNSET)

        _auth_header = d.pop("auth_header", UNSET)
        auth_header: Union[Unset, ModelGatewayPresetAuthHeader]
        if isinstance(_auth_header,  Unset):
            auth_header = UNSET
        else:
            auth_header = ModelGatewayPresetAuthHeader(_auth_header)




        note = d.pop("note", UNSET)

        website_url = d.pop("website_url", UNSET)

        keys_url = d.pop("keys_url", UNSET)

        _region_label = d.pop("region_label", UNSET)
        region_label: Union[Unset, ModelGatewayPresetRegionLabel]
        if isinstance(_region_label,  Unset):
            region_label = UNSET
        else:
            region_label = ModelGatewayPresetRegionLabel(_region_label)




        regions = []
        _regions = d.pop("regions", UNSET)
        for regions_item_data in (_regions or []):
            regions_item = ModelGatewayPresetRegion.from_dict(regions_item_data)



            regions.append(regions_item)


        recommended_models = cast(list[str], d.pop("recommended_models", UNSET))


        model_gateway_preset = cls(
            id=id,
            name=name,
            category=category,
            upstream_provider=upstream_provider,
            base_api=base_api,
            fetch_models=fetch_models,
            short_name=short_name,
            chat_base_url=chat_base_url,
            responses_base_url=responses_base_url,
            anthropic_base_url=anthropic_base_url,
            models_url=models_url,
            auth_header=auth_header,
            note=note,
            website_url=website_url,
            keys_url=keys_url,
            region_label=region_label,
            regions=regions,
            recommended_models=recommended_models,
        )


        model_gateway_preset.additional_properties = d
        return model_gateway_preset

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
