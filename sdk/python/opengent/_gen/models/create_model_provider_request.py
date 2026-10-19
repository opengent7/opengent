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

from ..models.create_model_provider_request_credential_mode import (
  CreateModelProviderRequestCredentialMode,
)
from ..models.create_model_provider_request_type import CreateModelProviderRequestType
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.provider_model import ProviderModel





T = TypeVar("T", bound="CreateModelProviderRequest")



@_attrs_define
class CreateModelProviderRequest:
    """ `api_key` 与 `secret_id` 二选一：提供 `api_key` 时自动创建租户级 `api_key` 密钥并引用它

        Attributes:
            type_ (CreateModelProviderRequestType):
            name (str):
            models (list['ProviderModel']):
            base_url (Union[Unset, str]):
            api_key (Union[Unset, str]):
            secret_id (Union[Unset, str]): 引用已有的租户级 `api_key` 密钥
            allowed_project_ids (Union[Unset, list[str]]):
            credential_mode (Union[Unset, CreateModelProviderRequestCredentialMode]): 凭据使用方式（需求文档
                §6.5，D-057）：`substitute`（默认）实例内只有占位凭据，模型请求经 Gateway 的凭据代换端点写入
                真实 Key；`direct` 把 Key 注入实例（兼容选项，租户安全策略不允许直接注入时不能选择；不能做用户隔离的执行目标上仍只用代换）。
     """

    type_: CreateModelProviderRequestType
    name: str
    models: list['ProviderModel']
    base_url: Union[Unset, str] = UNSET
    api_key: Union[Unset, str] = UNSET
    secret_id: Union[Unset, str] = UNSET
    allowed_project_ids: Union[Unset, list[str]] = UNSET
    credential_mode: Union[Unset, CreateModelProviderRequestCredentialMode] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.provider_model import ProviderModel
        type_ = self.type_.value

        name = self.name

        models = []
        for models_item_data in self.models:
            models_item = models_item_data.to_dict()
            models.append(models_item)



        base_url = self.base_url

        api_key = self.api_key

        secret_id = self.secret_id

        allowed_project_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.allowed_project_ids, Unset):
            allowed_project_ids = self.allowed_project_ids



        credential_mode: Union[Unset, str] = UNSET
        if not isinstance(self.credential_mode, Unset):
            credential_mode = self.credential_mode.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "type": type_,
            "name": name,
            "models": models,
        })
        if base_url is not UNSET:
            field_dict["base_url"] = base_url
        if api_key is not UNSET:
            field_dict["api_key"] = api_key
        if secret_id is not UNSET:
            field_dict["secret_id"] = secret_id
        if allowed_project_ids is not UNSET:
            field_dict["allowed_project_ids"] = allowed_project_ids
        if credential_mode is not UNSET:
            field_dict["credential_mode"] = credential_mode

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.provider_model import ProviderModel
        d = dict(src_dict)
        type_ = CreateModelProviderRequestType(d.pop("type"))




        name = d.pop("name")

        models = []
        _models = d.pop("models")
        for models_item_data in (_models):
            models_item = ProviderModel.from_dict(models_item_data)



            models.append(models_item)


        base_url = d.pop("base_url", UNSET)

        api_key = d.pop("api_key", UNSET)

        secret_id = d.pop("secret_id", UNSET)

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids", UNSET))


        _credential_mode = d.pop("credential_mode", UNSET)
        credential_mode: Union[Unset, CreateModelProviderRequestCredentialMode]
        if isinstance(_credential_mode,  Unset):
            credential_mode = UNSET
        else:
            credential_mode = CreateModelProviderRequestCredentialMode(_credential_mode)




        create_model_provider_request = cls(
            type_=type_,
            name=name,
            models=models,
            base_url=base_url,
            api_key=api_key,
            secret_id=secret_id,
            allowed_project_ids=allowed_project_ids,
            credential_mode=credential_mode,
        )


        create_model_provider_request.additional_properties = d
        return create_model_provider_request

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
