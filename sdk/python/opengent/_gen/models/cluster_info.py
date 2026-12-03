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

from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.cluster_node import ClusterNode
  from ..models.cluster_runtime_class import ClusterRuntimeClass
  from ..models.cluster_storage_class import ClusterStorageClass





T = TypeVar("T", bound="ClusterInfo")



@_attrs_define
class ClusterInfo:
    """ K8s / K3s 机器的 Operator 以整个集群为一个节点接入时上报的集群信息（Docker 节点没有此字段）。集群总容量为就绪节点可分配资源之和；成员节点快照完整且非空时（nodes_truncated 不为
    true），实例调度校验同架构就绪成员的单节点剩余容量（allocatable −
    requested），镜像构建槽位按同架构就绪成员的单节点可分配容量（allocatable）折算；快照被截断或未上报成员节点时退回按集群总量计算并交由 Kubernetes 调度器判定。

        Attributes:
            version (Union[Unset, str]): API Server 版本，例如 v1.36.2+k3s1
            nodes_truncated (Union[Unset, bool]): 集群节点列表被截断时为 true（新上报在总节点数超过 500 时写入；升级前未携带该字段但恰好保存了 500 条 nodes
                的旧记录在读取时同样推断为 true，此时省略 node_count 表示真实总数未知），nodes 最多包含前 500 个节点。
            node_count (Union[Unset, int]): 集群总节点数（含因上限未列入 nodes 的节点）。
            ready_node_count (Union[Unset, int]): 集群就绪节点总数（含因上限未列入 nodes 的就绪节点）。
            ready_arches (Union[Unset, list[str]]): 集群全部就绪节点的架构去重集合（截断前汇总）。
            nodes (Union[Unset, list['ClusterNode']]):
            storage_classes (Union[Unset, list['ClusterStorageClass']]):
            runtime_classes (Union[Unset, list['ClusterRuntimeClass']]):
     """

    version: Union[Unset, str] = UNSET
    nodes_truncated: Union[Unset, bool] = UNSET
    node_count: Union[Unset, int] = UNSET
    ready_node_count: Union[Unset, int] = UNSET
    ready_arches: Union[Unset, list[str]] = UNSET
    nodes: Union[Unset, list['ClusterNode']] = UNSET
    storage_classes: Union[Unset, list['ClusterStorageClass']] = UNSET
    runtime_classes: Union[Unset, list['ClusterRuntimeClass']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.cluster_node import ClusterNode
        from ..models.cluster_runtime_class import ClusterRuntimeClass
        from ..models.cluster_storage_class import ClusterStorageClass
        version = self.version

        nodes_truncated = self.nodes_truncated

        node_count = self.node_count

        ready_node_count = self.ready_node_count

        ready_arches: Union[Unset, list[str]] = UNSET
        if not isinstance(self.ready_arches, Unset):
            ready_arches = self.ready_arches



        nodes: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.nodes, Unset):
            nodes = []
            for nodes_item_data in self.nodes:
                nodes_item = nodes_item_data.to_dict()
                nodes.append(nodes_item)



        storage_classes: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.storage_classes, Unset):
            storage_classes = []
            for storage_classes_item_data in self.storage_classes:
                storage_classes_item = storage_classes_item_data.to_dict()
                storage_classes.append(storage_classes_item)



        runtime_classes: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.runtime_classes, Unset):
            runtime_classes = []
            for runtime_classes_item_data in self.runtime_classes:
                runtime_classes_item = runtime_classes_item_data.to_dict()
                runtime_classes.append(runtime_classes_item)




        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
        })
        if version is not UNSET:
            field_dict["version"] = version
        if nodes_truncated is not UNSET:
            field_dict["nodes_truncated"] = nodes_truncated
        if node_count is not UNSET:
            field_dict["node_count"] = node_count
        if ready_node_count is not UNSET:
            field_dict["ready_node_count"] = ready_node_count
        if ready_arches is not UNSET:
            field_dict["ready_arches"] = ready_arches
        if nodes is not UNSET:
            field_dict["nodes"] = nodes
        if storage_classes is not UNSET:
            field_dict["storage_classes"] = storage_classes
        if runtime_classes is not UNSET:
            field_dict["runtime_classes"] = runtime_classes

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.cluster_node import ClusterNode
        from ..models.cluster_runtime_class import ClusterRuntimeClass
        from ..models.cluster_storage_class import ClusterStorageClass
        d = dict(src_dict)
        version = d.pop("version", UNSET)

        nodes_truncated = d.pop("nodes_truncated", UNSET)

        node_count = d.pop("node_count", UNSET)

        ready_node_count = d.pop("ready_node_count", UNSET)

        ready_arches = cast(list[str], d.pop("ready_arches", UNSET))


        nodes = []
        _nodes = d.pop("nodes", UNSET)
        for nodes_item_data in (_nodes or []):
            nodes_item = ClusterNode.from_dict(nodes_item_data)



            nodes.append(nodes_item)


        storage_classes = []
        _storage_classes = d.pop("storage_classes", UNSET)
        for storage_classes_item_data in (_storage_classes or []):
            storage_classes_item = ClusterStorageClass.from_dict(storage_classes_item_data)



            storage_classes.append(storage_classes_item)


        runtime_classes = []
        _runtime_classes = d.pop("runtime_classes", UNSET)
        for runtime_classes_item_data in (_runtime_classes or []):
            runtime_classes_item = ClusterRuntimeClass.from_dict(runtime_classes_item_data)



            runtime_classes.append(runtime_classes_item)


        cluster_info = cls(
            version=version,
            nodes_truncated=nodes_truncated,
            node_count=node_count,
            ready_node_count=ready_node_count,
            ready_arches=ready_arches,
            nodes=nodes,
            storage_classes=storage_classes,
            runtime_classes=runtime_classes,
        )


        cluster_info.additional_properties = d
        return cluster_info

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
