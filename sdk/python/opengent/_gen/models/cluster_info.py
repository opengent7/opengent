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
    """ K8s / K3s 机器的 Operator 以整个集群为一个节点接入时上报的集群信息（Docker 节点没有此字段）。节点只用于展示与 nodeSelector，容量以集群为单位。

        Attributes:
            version (Union[Unset, str]): API Server 版本，例如 v1.36.2+k3s1
            nodes (Union[Unset, list['ClusterNode']]):
            storage_classes (Union[Unset, list['ClusterStorageClass']]):
            runtime_classes (Union[Unset, list['ClusterRuntimeClass']]):
     """

    version: Union[Unset, str] = UNSET
    nodes: Union[Unset, list['ClusterNode']] = UNSET
    storage_classes: Union[Unset, list['ClusterStorageClass']] = UNSET
    runtime_classes: Union[Unset, list['ClusterRuntimeClass']] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.cluster_node import ClusterNode
        from ..models.cluster_runtime_class import ClusterRuntimeClass
        from ..models.cluster_storage_class import ClusterStorageClass
        version = self.version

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
