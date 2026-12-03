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

from ..models.node_firewall_status import NodeFirewallStatus
from ..models.node_status import NodeStatus
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.cluster_info import ClusterInfo
  from ..models.node_resources import NodeResources





T = TypeVar("T", bound="Node")



@_attrs_define
class Node:
    """ 
        Attributes:
            id (str):
            hostname (str):
            status (NodeStatus):
            agent_version (str):
            os (str):
            arch (str):
            kernel (str):
            form_factor (str): bare-metal / kvm-vm / container-vps
            kvm (bool):
            sandbox_runtimes (list[str]):
            cgroup_version (str):
            capacity (NodeResources):
            used (NodeResources):
            running_instances (int):
            cordoned (bool):
            draining (bool):
            firewall_healthy (bool): 当前连接已确认出站防护健康；未知或故障均为 false，节点禁止新调度及自动恢复。
            firewall_status (NodeFirewallStatus): unknown 表示当前连接尚未收到明确健康报告（包括旧 Agent 未上报），需检查或升级 Node Agent；healthy
                表示防护已确认，unhealthy 表示防护故障。
            created_at (datetime.datetime):
            external (Union[Unset, NodeResources]):
            last_heartbeat_at (Union[Unset, datetime.datetime]):
            cluster (Union[Unset, ClusterInfo]): K8s / K3s 机器的 Operator 以整个集群为一个节点接入时上报的集群信息（Docker
                节点没有此字段）。集群总容量为就绪节点可分配资源之和；成员节点快照完整且非空时（nodes_truncated 不为 true），实例调度校验同架构就绪成员的单节点剩余容量（allocatable −
                requested），镜像构建槽位按同架构就绪成员的单节点可分配容量（allocatable）折算；快照被截断或未上报成员节点时退回按集群总量计算并交由 Kubernetes 调度器判定。
     """

    id: str
    hostname: str
    status: NodeStatus
    agent_version: str
    os: str
    arch: str
    kernel: str
    form_factor: str
    kvm: bool
    sandbox_runtimes: list[str]
    cgroup_version: str
    capacity: 'NodeResources'
    used: 'NodeResources'
    running_instances: int
    cordoned: bool
    draining: bool
    firewall_healthy: bool
    firewall_status: NodeFirewallStatus
    created_at: datetime.datetime
    external: Union[Unset, 'NodeResources'] = UNSET
    last_heartbeat_at: Union[Unset, datetime.datetime] = UNSET
    cluster: Union[Unset, 'ClusterInfo'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.cluster_info import ClusterInfo
        from ..models.node_resources import NodeResources
        id = self.id

        hostname = self.hostname

        status = self.status.value

        agent_version = self.agent_version

        os = self.os

        arch = self.arch

        kernel = self.kernel

        form_factor = self.form_factor

        kvm = self.kvm

        sandbox_runtimes = self.sandbox_runtimes



        cgroup_version = self.cgroup_version

        capacity = self.capacity.to_dict()

        used = self.used.to_dict()

        running_instances = self.running_instances

        cordoned = self.cordoned

        draining = self.draining

        firewall_healthy = self.firewall_healthy

        firewall_status = self.firewall_status.value

        created_at = self.created_at.isoformat()

        external: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.external, Unset):
            external = self.external.to_dict()

        last_heartbeat_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_heartbeat_at, Unset):
            last_heartbeat_at = self.last_heartbeat_at.isoformat()

        cluster: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.cluster, Unset):
            cluster = self.cluster.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "hostname": hostname,
            "status": status,
            "agent_version": agent_version,
            "os": os,
            "arch": arch,
            "kernel": kernel,
            "form_factor": form_factor,
            "kvm": kvm,
            "sandbox_runtimes": sandbox_runtimes,
            "cgroup_version": cgroup_version,
            "capacity": capacity,
            "used": used,
            "running_instances": running_instances,
            "cordoned": cordoned,
            "draining": draining,
            "firewall_healthy": firewall_healthy,
            "firewall_status": firewall_status,
            "created_at": created_at,
        })
        if external is not UNSET:
            field_dict["external"] = external
        if last_heartbeat_at is not UNSET:
            field_dict["last_heartbeat_at"] = last_heartbeat_at
        if cluster is not UNSET:
            field_dict["cluster"] = cluster

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.cluster_info import ClusterInfo
        from ..models.node_resources import NodeResources
        d = dict(src_dict)
        id = d.pop("id")

        hostname = d.pop("hostname")

        status = NodeStatus(d.pop("status"))




        agent_version = d.pop("agent_version")

        os = d.pop("os")

        arch = d.pop("arch")

        kernel = d.pop("kernel")

        form_factor = d.pop("form_factor")

        kvm = d.pop("kvm")

        sandbox_runtimes = cast(list[str], d.pop("sandbox_runtimes"))


        cgroup_version = d.pop("cgroup_version")

        capacity = NodeResources.from_dict(d.pop("capacity"))




        used = NodeResources.from_dict(d.pop("used"))




        running_instances = d.pop("running_instances")

        cordoned = d.pop("cordoned")

        draining = d.pop("draining")

        firewall_healthy = d.pop("firewall_healthy")

        firewall_status = NodeFirewallStatus(d.pop("firewall_status"))




        created_at = isoparse(d.pop("created_at"))




        _external = d.pop("external", UNSET)
        external: Union[Unset, NodeResources]
        if isinstance(_external,  Unset):
            external = UNSET
        else:
            external = NodeResources.from_dict(_external)




        _last_heartbeat_at = d.pop("last_heartbeat_at", UNSET)
        last_heartbeat_at: Union[Unset, datetime.datetime]
        if isinstance(_last_heartbeat_at,  Unset):
            last_heartbeat_at = UNSET
        else:
            last_heartbeat_at = isoparse(_last_heartbeat_at)




        _cluster = d.pop("cluster", UNSET)
        cluster: Union[Unset, ClusterInfo]
        if isinstance(_cluster,  Unset):
            cluster = UNSET
        else:
            cluster = ClusterInfo.from_dict(_cluster)




        node = cls(
            id=id,
            hostname=hostname,
            status=status,
            agent_version=agent_version,
            os=os,
            arch=arch,
            kernel=kernel,
            form_factor=form_factor,
            kvm=kvm,
            sandbox_runtimes=sandbox_runtimes,
            cgroup_version=cgroup_version,
            capacity=capacity,
            used=used,
            running_instances=running_instances,
            cordoned=cordoned,
            draining=draining,
            firewall_healthy=firewall_healthy,
            firewall_status=firewall_status,
            created_at=created_at,
            external=external,
            last_heartbeat_at=last_heartbeat_at,
            cluster=cluster,
        )


        node.additional_properties = d
        return node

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
