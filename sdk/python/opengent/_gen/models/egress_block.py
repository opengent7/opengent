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

from ..types import UNSET, Unset

T = TypeVar("T", bound="EgressBlock")



@_attrs_define
class EgressBlock:
    """ 
        Attributes:
            id (str):
            instance_id (str):
            project_id (str):
            host (str): 目标域名（DNS、SNI 或 Host）；直连地址时为空
            addr (str): 目标地址（解析结果或直连 IP）
            port (int): 目标端口；DNS 查询时为 0
            reason (str): dns_not_allowed、domain_not_allowed、address_not_allowed、no_target_host、resolve_failed
            count (int):
            first_seen_at (datetime.datetime):
            last_seen_at (datetime.datetime):
     """

    id: str
    instance_id: str
    project_id: str
    host: str
    addr: str
    port: int
    reason: str
    count: int
    first_seen_at: datetime.datetime
    last_seen_at: datetime.datetime
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        id = self.id

        instance_id = self.instance_id

        project_id = self.project_id

        host = self.host

        addr = self.addr

        port = self.port

        reason = self.reason

        count = self.count

        first_seen_at = self.first_seen_at.isoformat()

        last_seen_at = self.last_seen_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "instance_id": instance_id,
            "project_id": project_id,
            "host": host,
            "addr": addr,
            "port": port,
            "reason": reason,
            "count": count,
            "first_seen_at": first_seen_at,
            "last_seen_at": last_seen_at,
        })

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        id = d.pop("id")

        instance_id = d.pop("instance_id")

        project_id = d.pop("project_id")

        host = d.pop("host")

        addr = d.pop("addr")

        port = d.pop("port")

        reason = d.pop("reason")

        count = d.pop("count")

        first_seen_at = isoparse(d.pop("first_seen_at"))




        last_seen_at = isoparse(d.pop("last_seen_at"))




        egress_block = cls(
            id=id,
            instance_id=instance_id,
            project_id=project_id,
            host=host,
            addr=addr,
            port=port,
            reason=reason,
            count=count,
            first_seen_at=first_seen_at,
            last_seen_at=last_seen_at,
        )


        egress_block.additional_properties = d
        return egress_block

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
