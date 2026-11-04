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

from ..models.target_access_mode import TargetAccessMode
from ..models.target_min_sandbox_level import TargetMinSandboxLevel
from ..models.target_role import TargetRole
from ..models.target_status import TargetStatus
from ..models.target_type import TargetType
from ..models.target_visibility import TargetVisibility
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.sandbox_target_config import SandboxTargetConfig
  from ..models.target_labels import TargetLabels





T = TypeVar("T", bound="Target")



@_attrs_define
class Target:
    """ 
        Attributes:
            id (str):
            name (str):
            type_ (TargetType):
            access_mode (TargetAccessMode): `agent`：在机器 / 集群上运行的 Node Agent 或 Operator 经出站隧道接入（注册令牌）；`api`：K8s API 直连（模式
                B），平台以受限 ServiceAccount 管理集群
            visibility (TargetVisibility): `owner` 表示成员自助接入的 SSH 机器，由服务端赋值，不能通过接口设置
            project_ids (list[str]): `visibility` 为 `projects` 时可用的项目；不能查看全部机器的调用者只看到其中自己所属的项目
            min_sandbox_level (TargetMinSandboxLevel):
            labels (TargetLabels):
            status (TargetStatus): pending 表示还没有节点；ready 表示至少一个 Ready 且未封锁的节点
            nodes_total (int):
            nodes_ready (int):
            pool (bool): 平台资源池的机器（超级管理员分配给本租户，只读；不显示节点与标签，实例至少运行在 gVisor 中，模型凭据只允许代换）
            created_at (datetime.datetime):
            owner_id (Union[None, Unset, str]): 成员自助接入机器的所有者；管理员可见，其他成员不可见
            owner_name (Union[None, Unset, str]): 所有者显示名；所有者被删除后为空
            sandbox (Union[Unset, SandboxTargetConfig]):
            role (Union[Unset, TargetRole]): `builder` 表示自定义镜像构建机（只执行构建，不运行实例）
            build_enabled (Union[Unset, bool]): 兼作本租户的构建机（单租户部署）
     """

    id: str
    name: str
    type_: TargetType
    access_mode: TargetAccessMode
    visibility: TargetVisibility
    project_ids: list[str]
    min_sandbox_level: TargetMinSandboxLevel
    labels: 'TargetLabels'
    status: TargetStatus
    nodes_total: int
    nodes_ready: int
    pool: bool
    created_at: datetime.datetime
    owner_id: Union[None, Unset, str] = UNSET
    owner_name: Union[None, Unset, str] = UNSET
    sandbox: Union[Unset, 'SandboxTargetConfig'] = UNSET
    role: Union[Unset, TargetRole] = UNSET
    build_enabled: Union[Unset, bool] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.sandbox_target_config import SandboxTargetConfig
        from ..models.target_labels import TargetLabels
        id = self.id

        name = self.name

        type_ = self.type_.value

        access_mode = self.access_mode.value

        visibility = self.visibility.value

        project_ids = self.project_ids



        min_sandbox_level = self.min_sandbox_level.value

        labels = self.labels.to_dict()

        status = self.status.value

        nodes_total = self.nodes_total

        nodes_ready = self.nodes_ready

        pool = self.pool

        created_at = self.created_at.isoformat()

        owner_id: Union[None, Unset, str]
        if isinstance(self.owner_id, Unset):
            owner_id = UNSET
        else:
            owner_id = self.owner_id

        owner_name: Union[None, Unset, str]
        if isinstance(self.owner_name, Unset):
            owner_name = UNSET
        else:
            owner_name = self.owner_name

        sandbox: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.sandbox, Unset):
            sandbox = self.sandbox.to_dict()

        role: Union[Unset, str] = UNSET
        if not isinstance(self.role, Unset):
            role = self.role.value


        build_enabled = self.build_enabled


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "name": name,
            "type": type_,
            "access_mode": access_mode,
            "visibility": visibility,
            "project_ids": project_ids,
            "min_sandbox_level": min_sandbox_level,
            "labels": labels,
            "status": status,
            "nodes_total": nodes_total,
            "nodes_ready": nodes_ready,
            "pool": pool,
            "created_at": created_at,
        })
        if owner_id is not UNSET:
            field_dict["owner_id"] = owner_id
        if owner_name is not UNSET:
            field_dict["owner_name"] = owner_name
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if role is not UNSET:
            field_dict["role"] = role
        if build_enabled is not UNSET:
            field_dict["build_enabled"] = build_enabled

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.sandbox_target_config import SandboxTargetConfig
        from ..models.target_labels import TargetLabels
        d = dict(src_dict)
        id = d.pop("id")

        name = d.pop("name")

        type_ = TargetType(d.pop("type"))




        access_mode = TargetAccessMode(d.pop("access_mode"))




        visibility = TargetVisibility(d.pop("visibility"))




        project_ids = cast(list[str], d.pop("project_ids"))


        min_sandbox_level = TargetMinSandboxLevel(d.pop("min_sandbox_level"))




        labels = TargetLabels.from_dict(d.pop("labels"))




        status = TargetStatus(d.pop("status"))




        nodes_total = d.pop("nodes_total")

        nodes_ready = d.pop("nodes_ready")

        pool = d.pop("pool")

        created_at = isoparse(d.pop("created_at"))




        def _parse_owner_id(data: object) -> Union[None, Unset, str]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(Union[None, Unset, str], data)

        owner_id = _parse_owner_id(d.pop("owner_id", UNSET))


        def _parse_owner_name(data: object) -> Union[None, Unset, str]:
            if data is None:
                return data
            if isinstance(data, Unset):
                return data
            return cast(Union[None, Unset, str], data)

        owner_name = _parse_owner_name(d.pop("owner_name", UNSET))


        _sandbox = d.pop("sandbox", UNSET)
        sandbox: Union[Unset, SandboxTargetConfig]
        if isinstance(_sandbox,  Unset):
            sandbox = UNSET
        else:
            sandbox = SandboxTargetConfig.from_dict(_sandbox)




        _role = d.pop("role", UNSET)
        role: Union[Unset, TargetRole]
        if isinstance(_role,  Unset):
            role = UNSET
        else:
            role = TargetRole(_role)




        build_enabled = d.pop("build_enabled", UNSET)

        target = cls(
            id=id,
            name=name,
            type_=type_,
            access_mode=access_mode,
            visibility=visibility,
            project_ids=project_ids,
            min_sandbox_level=min_sandbox_level,
            labels=labels,
            status=status,
            nodes_total=nodes_total,
            nodes_ready=nodes_ready,
            pool=pool,
            created_at=created_at,
            owner_id=owner_id,
            owner_name=owner_name,
            sandbox=sandbox,
            role=role,
            build_enabled=build_enabled,
        )


        target.additional_properties = d
        return target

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
