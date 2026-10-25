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
  cast,
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.instance_event_type import InstanceEventType
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.instance_event_data import InstanceEventData





T = TypeVar("T", bound="InstanceEvent")



@_attrs_define
class InstanceEvent:
    """ 
        Attributes:
            seq (int): 事件序号（与事件流的事件 `id` 相同）
            type_ (InstanceEventType):
            data (InstanceEventData): 与事件流中同类事件的 `data` 相同
            created_at (datetime.datetime):
     """

    seq: int
    type_: InstanceEventType
    data: 'InstanceEventData'
    created_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_event_data import InstanceEventData
        seq = self.seq

        type_ = self.type_.value

        data = self.data.to_dict()

        created_at = self.created_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "seq": seq,
            "type": type_,
            "data": data,
            "created_at": created_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_event_data import InstanceEventData
        d = dict(src_dict)
        seq = d.pop("seq")

        type_ = InstanceEventType(d.pop("type"))




        data = InstanceEventData.from_dict(d.pop("data"))




        created_at = isoparse(d.pop("created_at"))




        instance_event = cls(
            seq=seq,
            type_=type_,
            data=data,
            created_at=created_at,
        )


        instance_event.additional_properties = d
        return instance_event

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
