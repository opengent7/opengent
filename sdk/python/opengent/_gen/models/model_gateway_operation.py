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

from ..models.model_gateway_operation_status import ModelGatewayOperationStatus
from ..models.model_gateway_operation_type import ModelGatewayOperationType
from ..models.model_gateway_operation_warnings_item import (
    ModelGatewayOperationWarningsItem,
)
from ..types import UNSET, Unset

T = TypeVar("T", bound="ModelGatewayOperation")



@_attrs_define
class ModelGatewayOperation:
    """ 外部连接的异步操作（托管轮换推理 Key）。只有状态、失败代码与警告，没有 Key。

        Attributes:
            id (str):
            provider_id (str):
            type_ (ModelGatewayOperationType):
            status (ModelGatewayOperationStatus):
            error_code (str): 失败代码（成功时为空串）：`old_key_not_found`（后端找不到连接当前的推理
                Key）、`old_key_ambiguous`、`version_mismatch`（后端版本不是
                锁定版本，不写入）、`verification_failed`（新 Key 的推理探测没有通过）、`connection_changed`（轮换期间推理 Key 被修改）、`interrupted`
                （执行中断）、`capability_unavailable`、`unavailable`（Gateway 不可达），或管理读取的失败分类（`management_forbidden`、
                `backend_precondition`、`upstream_http`、`timeout`、`isolation_required`…）。任何失败时旧 Key 照常可用。
            warnings (list[ModelGatewayOperationWarningsItem]): `old_key_not_revoked`：新 Key 已生效，但删除旧 Key 失败（旧 Key
                仍可用，下次轮换重试删除）；`cleanup_pending`：失败留下的托管 Key
                没有清理掉（下次轮换重试）；`original_key_kept`：连接选择保留原有的推理 Key（`rotation_delete_original_key: false`），新 Key 已生效，
                原 Key 留在后端照常可用。
            created_at (datetime.datetime):
            started_at (Union[Unset, datetime.datetime]):
            finished_at (Union[Unset, datetime.datetime]):
     """

    id: str
    provider_id: str
    type_: ModelGatewayOperationType
    status: ModelGatewayOperationStatus
    error_code: str
    warnings: list[ModelGatewayOperationWarningsItem]
    created_at: datetime.datetime
    started_at: Union[Unset, datetime.datetime] = UNSET
    finished_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        provider_id = self.provider_id

        type_ = self.type_.value

        status = self.status.value

        error_code = self.error_code

        warnings = []
        for warnings_item_data in self.warnings:
            warnings_item = warnings_item_data.value
            warnings.append(warnings_item)



        created_at = self.created_at.isoformat()

        started_at: Union[Unset, str] = UNSET
        if not isinstance(self.started_at, Unset):
            started_at = self.started_at.isoformat()

        finished_at: Union[Unset, str] = UNSET
        if not isinstance(self.finished_at, Unset):
            finished_at = self.finished_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "provider_id": provider_id,
            "type": type_,
            "status": status,
            "error_code": error_code,
            "warnings": warnings,
            "created_at": created_at,
        })
        if started_at is not UNSET:
            field_dict["started_at"] = started_at
        if finished_at is not UNSET:
            field_dict["finished_at"] = finished_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        provider_id = d.pop("provider_id")

        type_ = ModelGatewayOperationType(d.pop("type"))




        status = ModelGatewayOperationStatus(d.pop("status"))




        error_code = d.pop("error_code")

        warnings = []
        _warnings = d.pop("warnings")
        for warnings_item_data in (_warnings):
            warnings_item = ModelGatewayOperationWarningsItem(warnings_item_data)



            warnings.append(warnings_item)


        created_at = isoparse(d.pop("created_at"))




        _started_at = d.pop("started_at", UNSET)
        started_at: Union[Unset, datetime.datetime]
        if isinstance(_started_at,  Unset):
            started_at = UNSET
        else:
            started_at = isoparse(_started_at)




        _finished_at = d.pop("finished_at", UNSET)
        finished_at: Union[Unset, datetime.datetime]
        if isinstance(_finished_at,  Unset):
            finished_at = UNSET
        else:
            finished_at = isoparse(_finished_at)




        model_gateway_operation = cls(
            id=id,
            provider_id=provider_id,
            type_=type_,
            status=status,
            error_code=error_code,
            warnings=warnings,
            created_at=created_at,
            started_at=started_at,
            finished_at=finished_at,
        )


        model_gateway_operation.additional_properties = d
        return model_gateway_operation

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
