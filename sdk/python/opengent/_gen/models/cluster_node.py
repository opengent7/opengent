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
  from ..models.cluster_node_labels import ClusterNodeLabels
  from ..models.node_resources import NodeResources





T = TypeVar("T", bound="ClusterNode")



@_attrs_define
class ClusterNode:
    """ 
        Attributes:
            name (str):
            ready (bool): 就绪且可调度；只有就绪节点计入集群容量
            arch (str):
            os_image (str):
            kernel (str):
            container_runtime (str):
            allocatable (NodeResources):
            requested (Union[Unset, NodeResources]):
            labels (Union[Unset, ClusterNodeLabels]):
     """

    name: str
    ready: bool
    arch: str
    os_image: str
    kernel: str
    container_runtime: str
    allocatable: 'NodeResources'
    requested: Union[Unset, 'NodeResources'] = UNSET
    labels: Union[Unset, 'ClusterNodeLabels'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.cluster_node_labels import ClusterNodeLabels
        from ..models.node_resources import NodeResources
        name = self.name

        ready = self.ready

        arch = self.arch

        os_image = self.os_image

        kernel = self.kernel

        container_runtime = self.container_runtime

        allocatable = self.allocatable.to_dict()

        requested: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.requested, Unset):
            requested = self.requested.to_dict()

        labels: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.labels, Unset):
            labels = self.labels.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "ready": ready,
            "arch": arch,
            "os_image": os_image,
            "kernel": kernel,
            "container_runtime": container_runtime,
            "allocatable": allocatable,
        })
        if requested is not UNSET:
            field_dict["requested"] = requested
        if labels is not UNSET:
            field_dict["labels"] = labels

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.cluster_node_labels import ClusterNodeLabels
        from ..models.node_resources import NodeResources
        d = dict(src_dict)
        name = d.pop("name")

        ready = d.pop("ready")

        arch = d.pop("arch")

        os_image = d.pop("os_image")

        kernel = d.pop("kernel")

        container_runtime = d.pop("container_runtime")

        allocatable = NodeResources.from_dict(d.pop("allocatable"))




        _requested = d.pop("requested", UNSET)
        requested: Union[Unset, NodeResources]
        if isinstance(_requested,  Unset):
            requested = UNSET
        else:
            requested = NodeResources.from_dict(_requested)




        _labels = d.pop("labels", UNSET)
        labels: Union[Unset, ClusterNodeLabels]
        if isinstance(_labels,  Unset):
            labels = UNSET
        else:
            labels = ClusterNodeLabels.from_dict(_labels)




        cluster_node = cls(
            name=name,
            ready=ready,
            arch=arch,
            os_image=os_image,
            kernel=kernel,
            container_runtime=container_runtime,
            allocatable=allocatable,
            requested=requested,
            labels=labels,
        )


        cluster_node.additional_properties = d
        return cluster_node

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
