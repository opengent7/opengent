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

from ..models.model_provider_credential_mode import ModelProviderCredentialMode
from ..models.model_provider_type import ModelProviderType
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_provider_last_test import ModelProviderLastTest
  from ..models.provider_model import ProviderModel





T = TypeVar("T", bound="ModelProvider")



@_attrs_define
class ModelProvider:
    """ 
        Attributes:
            id (str):
            type_ (ModelProviderType):
            name (str):
            base_url (str): 为空表示官方地址
            models (list['ProviderModel']):
            secret_id (str): 引用的租户级 `api_key` 密钥
            api_key_last4 (str):
            allowed_project_ids (list[str]): 可用的项目；空表示全部项目
            credential_mode (ModelProviderCredentialMode): 凭据使用方式（需求文档 §6.5，D-057）：`substitute`（默认）实例内只有占位凭据，模型请求经 Gateway
                的凭据代换端点写入
                真实 Key；`direct` 把 Key 注入实例（兼容选项，租户安全策略不允许直接注入时不能选择；不能做用户隔离的执行目标上仍只用代换）。
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            last_test (Union[Unset, ModelProviderLastTest]): 最近一次连通性测试的结果（第 233 项）：只在模型供应商设置 `auto_test`
                开启且测试过时返回。不含上游正文、地址与 Key。
     """

    id: str
    type_: ModelProviderType
    name: str
    base_url: str
    models: list['ProviderModel']
    secret_id: str
    api_key_last4: str
    allowed_project_ids: list[str]
    credential_mode: ModelProviderCredentialMode
    created_at: datetime.datetime
    updated_at: datetime.datetime
    last_test: Union[Unset, 'ModelProviderLastTest'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_provider_last_test import ModelProviderLastTest
        from ..models.provider_model import ProviderModel
        id = self.id

        type_ = self.type_.value

        name = self.name

        base_url = self.base_url

        models = []
        for models_item_data in self.models:
            models_item = models_item_data.to_dict()
            models.append(models_item)



        secret_id = self.secret_id

        api_key_last4 = self.api_key_last4

        allowed_project_ids = self.allowed_project_ids



        credential_mode = self.credential_mode.value

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        last_test: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.last_test, Unset):
            last_test = self.last_test.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "type": type_,
            "name": name,
            "base_url": base_url,
            "models": models,
            "secret_id": secret_id,
            "api_key_last4": api_key_last4,
            "allowed_project_ids": allowed_project_ids,
            "credential_mode": credential_mode,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if last_test is not UNSET:
            field_dict["last_test"] = last_test

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_provider_last_test import ModelProviderLastTest
        from ..models.provider_model import ProviderModel
        d = dict(src_dict)
        id = d.pop("id")

        type_ = ModelProviderType(d.pop("type"))




        name = d.pop("name")

        base_url = d.pop("base_url")

        models = []
        _models = d.pop("models")
        for models_item_data in (_models):
            models_item = ProviderModel.from_dict(models_item_data)



            models.append(models_item)


        secret_id = d.pop("secret_id")

        api_key_last4 = d.pop("api_key_last4")

        allowed_project_ids = cast(list[str], d.pop("allowed_project_ids"))


        credential_mode = ModelProviderCredentialMode(d.pop("credential_mode"))




        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        _last_test = d.pop("last_test", UNSET)
        last_test: Union[Unset, ModelProviderLastTest]
        if isinstance(_last_test,  Unset):
            last_test = UNSET
        else:
            last_test = ModelProviderLastTest.from_dict(_last_test)




        model_provider = cls(
            id=id,
            type_=type_,
            name=name,
            base_url=base_url,
            models=models,
            secret_id=secret_id,
            api_key_last4=api_key_last4,
            allowed_project_ids=allowed_project_ids,
            credential_mode=credential_mode,
            created_at=created_at,
            updated_at=updated_at,
            last_test=last_test,
        )


        model_provider.additional_properties = d
        return model_provider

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
