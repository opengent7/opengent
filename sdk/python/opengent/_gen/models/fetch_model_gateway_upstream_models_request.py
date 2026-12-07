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

from ..models.fetch_model_gateway_upstream_models_request_auth_header import (
    FetchModelGatewayUpstreamModelsRequestAuthHeader,
)
from ..models.fetch_model_gateway_upstream_models_request_base_api import (
    FetchModelGatewayUpstreamModelsRequestBaseApi,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="FetchModelGatewayUpstreamModelsRequest")



@_attrs_define
class FetchModelGatewayUpstreamModelsRequest:
    """ 保存前或按当前表单拉取上游模型目录的请求（D-124）。

        Attributes:
            provider_id (Union[Unset, str]):
            base_url (Union[Unset, str]):
            base_api (Union[Unset, FetchModelGatewayUpstreamModelsRequestBaseApi]):
            chat_base_url (Union[Unset, str]):
            responses_base_url (Union[Unset, str]):
            anthropic_base_url (Union[Unset, str]):
            models_url (Union[Unset, str]):
            api_key (Union[Unset, str]):
            auth_header (Union[Unset, FetchModelGatewayUpstreamModelsRequestAuthHeader]):
     """

    provider_id: Union[Unset, str] = UNSET
    base_url: Union[Unset, str] = UNSET
    base_api: Union[Unset, FetchModelGatewayUpstreamModelsRequestBaseApi] = UNSET
    chat_base_url: Union[Unset, str] = UNSET
    responses_base_url: Union[Unset, str] = UNSET
    anthropic_base_url: Union[Unset, str] = UNSET
    models_url: Union[Unset, str] = UNSET
    api_key: Union[Unset, str] = UNSET
    auth_header: Union[Unset, FetchModelGatewayUpstreamModelsRequestAuthHeader] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        provider_id = self.provider_id

        base_url = self.base_url

        base_api: Union[Unset, str] = UNSET
        if not isinstance(self.base_api, Unset):
            base_api = self.base_api.value


        chat_base_url = self.chat_base_url

        responses_base_url = self.responses_base_url

        anthropic_base_url = self.anthropic_base_url

        models_url = self.models_url

        api_key = self.api_key

        auth_header: Union[Unset, str] = UNSET
        if not isinstance(self.auth_header, Unset):
            auth_header = self.auth_header.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if provider_id is not UNSET:
            field_dict["provider_id"] = provider_id
        if base_url is not UNSET:
            field_dict["base_url"] = base_url
        if base_api is not UNSET:
            field_dict["base_api"] = base_api
        if chat_base_url is not UNSET:
            field_dict["chat_base_url"] = chat_base_url
        if responses_base_url is not UNSET:
            field_dict["responses_base_url"] = responses_base_url
        if anthropic_base_url is not UNSET:
            field_dict["anthropic_base_url"] = anthropic_base_url
        if models_url is not UNSET:
            field_dict["models_url"] = models_url
        if api_key is not UNSET:
            field_dict["api_key"] = api_key
        if auth_header is not UNSET:
            field_dict["auth_header"] = auth_header

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        provider_id = d.pop("provider_id", UNSET)

        base_url = d.pop("base_url", UNSET)

        _base_api = d.pop("base_api", UNSET)
        base_api: Union[Unset, FetchModelGatewayUpstreamModelsRequestBaseApi]
        if isinstance(_base_api,  Unset):
            base_api = UNSET
        else:
            base_api = FetchModelGatewayUpstreamModelsRequestBaseApi(_base_api)




        chat_base_url = d.pop("chat_base_url", UNSET)

        responses_base_url = d.pop("responses_base_url", UNSET)

        anthropic_base_url = d.pop("anthropic_base_url", UNSET)

        models_url = d.pop("models_url", UNSET)

        api_key = d.pop("api_key", UNSET)

        _auth_header = d.pop("auth_header", UNSET)
        auth_header: Union[Unset, FetchModelGatewayUpstreamModelsRequestAuthHeader]
        if isinstance(_auth_header,  Unset):
            auth_header = UNSET
        else:
            auth_header = FetchModelGatewayUpstreamModelsRequestAuthHeader(_auth_header)




        fetch_model_gateway_upstream_models_request = cls(
            provider_id=provider_id,
            base_url=base_url,
            base_api=base_api,
            chat_base_url=chat_base_url,
            responses_base_url=responses_base_url,
            anthropic_base_url=anthropic_base_url,
            models_url=models_url,
            api_key=api_key,
            auth_header=auth_header,
        )


        fetch_model_gateway_upstream_models_request.additional_properties = d
        return fetch_model_gateway_upstream_models_request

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
