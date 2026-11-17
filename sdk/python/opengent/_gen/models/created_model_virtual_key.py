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

from ..models.model_virtual_key_revoked_reason import ModelVirtualKeyRevokedReason
from ..models.model_virtual_key_status import ModelVirtualKeyStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.model_gateway_endpoints import ModelGatewayEndpoints





T = TypeVar("T", bound="CreatedModelVirtualKey")



@_attrs_define
class CreatedModelVirtualKey:
    """ 
        Example:
            {'id': 'mvk_01j9z3k6x8q2w5e7r9t1y3u5i7', 'name': 'ci-eval', 'project_id': 'prj_01j9z3k6x8q2w5e7r9t1y3u5i7',
                'project_name': 'Backend', 'user_id': 'usr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'route_group_ids':
                ['mrg_01j9z3k6x8q2w5e7r9t1y3u5i7'], 'model_patterns': ['claude-*'], 'last4': '3k9P', 'status': 'active',
                'expires_at': '2027-01-23T08:00:00Z', 'created_at': '2026-10-25T08:00:00Z', 'token':
                'ogvk.mvk_01j9z3k6x8q2w5e7r9t1y3u5i7.q8Zr2Lw9Vb4Nc6Hd1Tf5Jx3k9P'}

        Attributes:
            id (str): Key ID（`mvk_` 前缀），也是令牌 `ogvk.<id>.<secret>` 的中间一段；只用于定位，不是凭据
            name (str):
            project_id (str):
            project_name (str):
            user_id (str): 所属成员或服务账号（`sa_`）
            route_group_ids (list[str]): 允许的路由组；空为不限制
            model_patterns (list[str]): 允许的模型名模式（`path.Match` 语法）；空为不限制
            last4 (str): 令牌末 4 位
            status (ModelVirtualKeyStatus):
            expires_at (datetime.datetime):
            created_at (datetime.datetime):
            token (str): 令牌 `ogvk.<id>.<secret>`（只在签发与轮换的响应中返回一次）
            user_email (Union[Unset, str]):
            user_name (Union[Unset, str]):
            instance_id (Union[Unset, str]): 绑定的实例；实例删除后 Key 失效
            revoked_at (Union[Unset, datetime.datetime]):
            revoked_reason (Union[Unset, ModelVirtualKeyRevokedReason]):
            rotated_at (Union[Unset, datetime.datetime]):
            last_used_at (Union[Unset, datetime.datetime]): 最近一次认证通过的时间（异步写入，约每分钟最多更新一次）
            endpoints (Union[Unset, ModelGatewayEndpoints]): 实例外推理入口（`model_gateway.public_url`）的各协议地址，可直接作为客户端的 Base URL
     """

    id: str
    name: str
    project_id: str
    project_name: str
    user_id: str
    route_group_ids: list[str]
    model_patterns: list[str]
    last4: str
    status: ModelVirtualKeyStatus
    expires_at: datetime.datetime
    created_at: datetime.datetime
    token: str
    user_email: Union[Unset, str] = UNSET
    user_name: Union[Unset, str] = UNSET
    instance_id: Union[Unset, str] = UNSET
    revoked_at: Union[Unset, datetime.datetime] = UNSET
    revoked_reason: Union[Unset, ModelVirtualKeyRevokedReason] = UNSET
    rotated_at: Union[Unset, datetime.datetime] = UNSET
    last_used_at: Union[Unset, datetime.datetime] = UNSET
    endpoints: Union[Unset, 'ModelGatewayEndpoints'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.model_gateway_endpoints import ModelGatewayEndpoints
        id = self.id

        name = self.name

        project_id = self.project_id

        project_name = self.project_name

        user_id = self.user_id

        route_group_ids = self.route_group_ids



        model_patterns = self.model_patterns



        last4 = self.last4

        status = self.status.value

        expires_at = self.expires_at.isoformat()

        created_at = self.created_at.isoformat()

        token = self.token

        user_email = self.user_email

        user_name = self.user_name

        instance_id = self.instance_id

        revoked_at: Union[Unset, str] = UNSET
        if not isinstance(self.revoked_at, Unset):
            revoked_at = self.revoked_at.isoformat()

        revoked_reason: Union[Unset, str] = UNSET
        if not isinstance(self.revoked_reason, Unset):
            revoked_reason = self.revoked_reason.value


        rotated_at: Union[Unset, str] = UNSET
        if not isinstance(self.rotated_at, Unset):
            rotated_at = self.rotated_at.isoformat()

        last_used_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_used_at, Unset):
            last_used_at = self.last_used_at.isoformat()

        endpoints: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.endpoints, Unset):
            endpoints = self.endpoints.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "name": name,
            "project_id": project_id,
            "project_name": project_name,
            "user_id": user_id,
            "route_group_ids": route_group_ids,
            "model_patterns": model_patterns,
            "last4": last4,
            "status": status,
            "expires_at": expires_at,
            "created_at": created_at,
            "token": token,
        })
        if user_email is not UNSET:
            field_dict["user_email"] = user_email
        if user_name is not UNSET:
            field_dict["user_name"] = user_name
        if instance_id is not UNSET:
            field_dict["instance_id"] = instance_id
        if revoked_at is not UNSET:
            field_dict["revoked_at"] = revoked_at
        if revoked_reason is not UNSET:
            field_dict["revoked_reason"] = revoked_reason
        if rotated_at is not UNSET:
            field_dict["rotated_at"] = rotated_at
        if last_used_at is not UNSET:
            field_dict["last_used_at"] = last_used_at
        if endpoints is not UNSET:
            field_dict["endpoints"] = endpoints

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.model_gateway_endpoints import ModelGatewayEndpoints
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        project_id = d.pop("project_id")

        project_name = d.pop("project_name")

        user_id = d.pop("user_id")

        route_group_ids = cast(list[str], d.pop("route_group_ids"))


        model_patterns = cast(list[str], d.pop("model_patterns"))


        last4 = d.pop("last4")

        status = ModelVirtualKeyStatus(d.pop("status"))




        expires_at = isoparse(d.pop("expires_at"))




        created_at = isoparse(d.pop("created_at"))




        token = d.pop("token")

        user_email = d.pop("user_email", UNSET)

        user_name = d.pop("user_name", UNSET)

        instance_id = d.pop("instance_id", UNSET)

        _revoked_at = d.pop("revoked_at", UNSET)
        revoked_at: Union[Unset, datetime.datetime]
        if isinstance(_revoked_at,  Unset):
            revoked_at = UNSET
        else:
            revoked_at = isoparse(_revoked_at)




        _revoked_reason = d.pop("revoked_reason", UNSET)
        revoked_reason: Union[Unset, ModelVirtualKeyRevokedReason]
        if isinstance(_revoked_reason,  Unset):
            revoked_reason = UNSET
        else:
            revoked_reason = ModelVirtualKeyRevokedReason(_revoked_reason)




        _rotated_at = d.pop("rotated_at", UNSET)
        rotated_at: Union[Unset, datetime.datetime]
        if isinstance(_rotated_at,  Unset):
            rotated_at = UNSET
        else:
            rotated_at = isoparse(_rotated_at)




        _last_used_at = d.pop("last_used_at", UNSET)
        last_used_at: Union[Unset, datetime.datetime]
        if isinstance(_last_used_at,  Unset):
            last_used_at = UNSET
        else:
            last_used_at = isoparse(_last_used_at)




        _endpoints = d.pop("endpoints", UNSET)
        endpoints: Union[Unset, ModelGatewayEndpoints]
        if isinstance(_endpoints,  Unset):
            endpoints = UNSET
        else:
            endpoints = ModelGatewayEndpoints.from_dict(_endpoints)




        created_model_virtual_key = cls(
            id=id,
            name=name,
            project_id=project_id,
            project_name=project_name,
            user_id=user_id,
            route_group_ids=route_group_ids,
            model_patterns=model_patterns,
            last4=last4,
            status=status,
            expires_at=expires_at,
            created_at=created_at,
            token=token,
            user_email=user_email,
            user_name=user_name,
            instance_id=instance_id,
            revoked_at=revoked_at,
            revoked_reason=revoked_reason,
            rotated_at=rotated_at,
            last_used_at=last_used_at,
            endpoints=endpoints,
        )


        created_model_virtual_key.additional_properties = d
        return created_model_virtual_key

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
