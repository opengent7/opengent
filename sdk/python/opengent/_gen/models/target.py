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
            visibility (TargetVisibility):
            project_ids (list[str]): `visibility` 为 `projects` 时可用的项目
            min_sandbox_level (TargetMinSandboxLevel):
            labels (TargetLabels):
            status (TargetStatus): pending 表示还没有节点；ready 表示至少一个 Ready 且未封锁的节点
            nodes_total (int):
            nodes_ready (int):
            pool (bool): 平台资源池的机器（超级管理员分配给本租户，只读；不显示节点与标签，实例至少运行在 gVisor 中，模型凭据只允许代换）
            created_at (datetime.datetime):
            sandbox (Union[Unset, SandboxTargetConfig]):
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
    sandbox: Union[Unset, 'SandboxTargetConfig'] = UNSET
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

        sandbox: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.sandbox, Unset):
            sandbox = self.sandbox.to_dict()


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
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox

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




        _sandbox = d.pop("sandbox", UNSET)
        sandbox: Union[Unset, SandboxTargetConfig]
        if isinstance(_sandbox,  Unset):
            sandbox = UNSET
        else:
            sandbox = SandboxTargetConfig.from_dict(_sandbox)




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
            sandbox=sandbox,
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
