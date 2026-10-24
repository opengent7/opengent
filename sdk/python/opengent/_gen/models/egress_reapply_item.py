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

from ..models.egress_reapply_item_status import EgressReapplyItemStatus
from ..types import UNSET, Unset

T = TypeVar("T", bound="EgressReapplyItem")



@_attrs_define
class EgressReapplyItem:
    """ 
        Attributes:
            instance_id (str):
            name (str):
            state (str): 实例当时的状态
            status (EgressReapplyItemStatus): `applied`：已下发；`not_running`：沙箱没有在运行（休眠、停止），规则没有改动，实例运行后再执行一次；
                `unsupported`：该平台或托管方式不能原地更新（E2B Embed、CubeSandbox 等未核实的兼容实现，以及其他驱动），需要重建实例；
                `failed`：下发失败（`message`）。
            message (Union[Unset, str]):
     """

    instance_id: str
    name: str
    state: str
    status: EgressReapplyItemStatus
    message: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        instance_id = self.instance_id

        name = self.name

        state = self.state

        status = self.status.value

        message = self.message


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "instance_id": instance_id,
            "name": name,
            "state": state,
            "status": status,
        })
        if message is not UNSET:
            field_dict["message"] = message

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        instance_id = d.pop("instance_id")

        name = d.pop("name")

        state = d.pop("state")

        status = EgressReapplyItemStatus(d.pop("status"))




        message = d.pop("message", UNSET)

        egress_reapply_item = cls(
            instance_id=instance_id,
            name=name,
            state=state,
            status=status,
            message=message,
        )


        egress_reapply_item.additional_properties = d
        return egress_reapply_item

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
