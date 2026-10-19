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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.notification_data import NotificationData





T = TypeVar("T", bound="Notification")



@_attrs_define
class Notification:
    """ 
        Attributes:
            id (str):
            type_ (str): 通知类型，例如 member.joined
            title (str):
            body (str):
            data (NotificationData):
            created_at (datetime.datetime):
            tenant_id (Union[Unset, str]):
            read_at (Union[Unset, datetime.datetime]):
     """

    id: str
    type_: str
    title: str
    body: str
    data: 'NotificationData'
    created_at: datetime.datetime
    tenant_id: Union[Unset, str] = UNSET
    read_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.notification_data import NotificationData
        id = self.id

        type_ = self.type_

        title = self.title

        body = self.body

        data = self.data.to_dict()

        created_at = self.created_at.isoformat()

        tenant_id = self.tenant_id

        read_at: Union[Unset, str] = UNSET
        if not isinstance(self.read_at, Unset):
            read_at = self.read_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "type": type_,
            "title": title,
            "body": body,
            "data": data,
            "created_at": created_at,
        })
        if tenant_id is not UNSET:
            field_dict["tenant_id"] = tenant_id
        if read_at is not UNSET:
            field_dict["read_at"] = read_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.notification_data import NotificationData
        d = dict(src_dict)
        id = d.pop("id")

        type_ = d.pop("type")

        title = d.pop("title")

        body = d.pop("body")

        data = NotificationData.from_dict(d.pop("data"))




        created_at = isoparse(d.pop("created_at"))




        tenant_id = d.pop("tenant_id", UNSET)

        _read_at = d.pop("read_at", UNSET)
        read_at: Union[Unset, datetime.datetime]
        if isinstance(_read_at,  Unset):
            read_at = UNSET
        else:
            read_at = isoparse(_read_at)




        notification = cls(
            id=id,
            type_=type_,
            title=title,
            body=body,
            data=data,
            created_at=created_at,
            tenant_id=tenant_id,
            read_at=read_at,
        )


        notification.additional_properties = d
        return notification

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
