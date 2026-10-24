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

from ..models.model_gateway_model_sync_auto_disable_skipped import (
  ModelGatewayModelSyncAutoDisableSkipped,
)
from ..models.model_gateway_model_sync_model_sync import ModelGatewayModelSyncModelSync
from ..models.model_gateway_sync_result import ModelGatewaySyncResult
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_sync_disabled_entry import ModelGatewaySyncDisabledEntry
  from ..models.model_gateway_upstream_model import ModelGatewayUpstreamModel





T = TypeVar("T", bound="ModelGatewayModelSync")



@_attrs_define
class ModelGatewayModelSync:
    """ 连接的模型同步状态或一次同步的结果（不含上游原始响应、地址与凭据）。

        Attributes:
            model_sync (ModelGatewayModelSyncModelSync):
            auto_disable_missing (bool):
            disable_on_empty_list (bool):
            notify_email (bool):
            truncated (bool): 上次成功读取的上游列表多于 500 个模型，只保存了前 500 个（此时不自动停用）
            addable (list['ModelGatewayUpstreamModel']): 上游有、目录中没有对应 `backend_model` 的模型（按上游顺序）；添加仍需管理员确认
            last_synced_at (Union[Unset, datetime.datetime]): 最近一次同步尝试的时间；从未同步时省略
            result (Union[Unset, ModelGatewaySyncResult]): 一次模型同步的结果：`ok` 成功；`gateway_unavailable` Gateway
                不可达；其余为读取上游模型列表失败的分类，取值与含义同
                `ModelGatewayConnectionTestResult.error_class`。只有类别，不含上游正文。
            models_checked_at (Union[Unset, datetime.datetime]): 最近一次成功读取上游模型列表的时间（`addable` 依据的列表）；从未成功时省略
            disabled_entries (Union[Unset, list['ModelGatewaySyncDisabledEntry']]): 只在 `:sync-models` 的响应中：本次自动停用的目录条目
            auto_disable_skipped (Union[Unset, ModelGatewayModelSyncAutoDisableSkipped]): 只在 `:sync-models`
                的响应中：连接开启了自动停用，但上游列表被截断或为空，本次没有自动停用
     """

    model_sync: ModelGatewayModelSyncModelSync
    auto_disable_missing: bool
    disable_on_empty_list: bool
    notify_email: bool
    truncated: bool
    addable: list['ModelGatewayUpstreamModel']
    last_synced_at: Union[Unset, datetime.datetime] = UNSET
    result: Union[Unset, ModelGatewaySyncResult] = UNSET
    models_checked_at: Union[Unset, datetime.datetime] = UNSET
    disabled_entries: Union[Unset, list['ModelGatewaySyncDisabledEntry']] = UNSET
    auto_disable_skipped: Union[Unset, ModelGatewayModelSyncAutoDisableSkipped] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_sync_disabled_entry import (
          ModelGatewaySyncDisabledEntry,
        )
        from ..models.model_gateway_upstream_model import ModelGatewayUpstreamModel
        model_sync = self.model_sync.value

        auto_disable_missing = self.auto_disable_missing

        disable_on_empty_list = self.disable_on_empty_list

        notify_email = self.notify_email

        truncated = self.truncated

        addable = []
        for addable_item_data in self.addable:
            addable_item = addable_item_data.to_dict()
            addable.append(addable_item)



        last_synced_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_synced_at, Unset):
            last_synced_at = self.last_synced_at.isoformat()

        result: Union[Unset, str] = UNSET
        if not isinstance(self.result, Unset):
            result = self.result.value


        models_checked_at: Union[Unset, str] = UNSET
        if not isinstance(self.models_checked_at, Unset):
            models_checked_at = self.models_checked_at.isoformat()

        disabled_entries: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.disabled_entries, Unset):
            disabled_entries = []
            for disabled_entries_item_data in self.disabled_entries:
                disabled_entries_item = disabled_entries_item_data.to_dict()
                disabled_entries.append(disabled_entries_item)



        auto_disable_skipped: Union[Unset, str] = UNSET
        if not isinstance(self.auto_disable_skipped, Unset):
            auto_disable_skipped = self.auto_disable_skipped.value



        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "model_sync": model_sync,
            "auto_disable_missing": auto_disable_missing,
            "disable_on_empty_list": disable_on_empty_list,
            "notify_email": notify_email,
            "truncated": truncated,
            "addable": addable,
        })
        if last_synced_at is not UNSET:
            field_dict["last_synced_at"] = last_synced_at
        if result is not UNSET:
            field_dict["result"] = result
        if models_checked_at is not UNSET:
            field_dict["models_checked_at"] = models_checked_at
        if disabled_entries is not UNSET:
            field_dict["disabled_entries"] = disabled_entries
        if auto_disable_skipped is not UNSET:
            field_dict["auto_disable_skipped"] = auto_disable_skipped

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_sync_disabled_entry import (
          ModelGatewaySyncDisabledEntry,
        )
        from ..models.model_gateway_upstream_model import ModelGatewayUpstreamModel
        d = dict(src_dict)
        model_sync = ModelGatewayModelSyncModelSync(d.pop("model_sync"))




        auto_disable_missing = d.pop("auto_disable_missing")

        disable_on_empty_list = d.pop("disable_on_empty_list")

        notify_email = d.pop("notify_email")

        truncated = d.pop("truncated")

        addable = []
        _addable = d.pop("addable")
        for addable_item_data in (_addable):
            addable_item = ModelGatewayUpstreamModel.from_dict(addable_item_data)



            addable.append(addable_item)


        _last_synced_at = d.pop("last_synced_at", UNSET)
        last_synced_at: Union[Unset, datetime.datetime]
        if isinstance(_last_synced_at,  Unset):
            last_synced_at = UNSET
        else:
            last_synced_at = isoparse(_last_synced_at)




        _result = d.pop("result", UNSET)
        result: Union[Unset, ModelGatewaySyncResult]
        if isinstance(_result,  Unset):
            result = UNSET
        else:
            result = ModelGatewaySyncResult(_result)




        _models_checked_at = d.pop("models_checked_at", UNSET)
        models_checked_at: Union[Unset, datetime.datetime]
        if isinstance(_models_checked_at,  Unset):
            models_checked_at = UNSET
        else:
            models_checked_at = isoparse(_models_checked_at)




        disabled_entries = []
        _disabled_entries = d.pop("disabled_entries", UNSET)
        for disabled_entries_item_data in (_disabled_entries or []):
            disabled_entries_item = ModelGatewaySyncDisabledEntry.from_dict(disabled_entries_item_data)



            disabled_entries.append(disabled_entries_item)


        _auto_disable_skipped = d.pop("auto_disable_skipped", UNSET)
        auto_disable_skipped: Union[Unset, ModelGatewayModelSyncAutoDisableSkipped]
        if isinstance(_auto_disable_skipped,  Unset):
            auto_disable_skipped = UNSET
        else:
            auto_disable_skipped = ModelGatewayModelSyncAutoDisableSkipped(_auto_disable_skipped)




        model_gateway_model_sync = cls(
            model_sync=model_sync,
            auto_disable_missing=auto_disable_missing,
            disable_on_empty_list=disable_on_empty_list,
            notify_email=notify_email,
            truncated=truncated,
            addable=addable,
            last_synced_at=last_synced_at,
            result=result,
            models_checked_at=models_checked_at,
            disabled_entries=disabled_entries,
            auto_disable_skipped=auto_disable_skipped,
        )


        model_gateway_model_sync.additional_properties = d
        return model_gateway_model_sync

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
