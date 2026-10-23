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
  from ..models.k8s_credential_warning import K8SCredentialWarning





T = TypeVar("T", bound="K8SCredentialCheck")



@_attrs_define
class K8SCredentialCheck:
    """ 
        Attributes:
            ok (bool): 集群可达且权限齐全
            reachable (bool):
            missing (list[str]): 缺少的权限，例如 `create daemonsets.apps in opengent-system`
            storage_classes (list[str]):
            runtime_classes (list[str]):
            warnings (list['K8SCredentialWarning']): 只影响部分功能的问题（不影响 `ok`：集群照常 Ready，标准镜像的实例照常运行）；没有时为空数组。`code` 取
                `custom_image_pull_secret`（集群内的隧道组件不能写入实例命名空间的镜像拉取 Secret `og-registry`，使用自定义镜像的
                实例在该集群上以 `REGISTRY_SECRET_FORBIDDEN` 启动失败；重新执行 RBAC 清单即可恢复）。
            checked_at (datetime.datetime):
            version (Union[Unset, str]):
            error (Union[Unset, str]):
     """

    ok: bool
    reachable: bool
    missing: list[str]
    storage_classes: list[str]
    runtime_classes: list[str]
    warnings: list['K8SCredentialWarning']
    checked_at: datetime.datetime
    version: Union[Unset, str] = UNSET
    error: Union[Unset, str] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.k8s_credential_warning import K8SCredentialWarning
        ok = self.ok

        reachable = self.reachable

        missing = self.missing



        storage_classes = self.storage_classes



        runtime_classes = self.runtime_classes



        warnings = []
        for warnings_item_data in self.warnings:
            warnings_item = warnings_item_data.to_dict()
            warnings.append(warnings_item)



        checked_at = self.checked_at.isoformat()

        version = self.version

        error = self.error


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "ok": ok,
            "reachable": reachable,
            "missing": missing,
            "storage_classes": storage_classes,
            "runtime_classes": runtime_classes,
            "warnings": warnings,
            "checked_at": checked_at,
        })
        if version is not UNSET:
            field_dict["version"] = version
        if error is not UNSET:
            field_dict["error"] = error

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.k8s_credential_warning import K8SCredentialWarning
        d = dict(src_dict)
        ok = d.pop("ok")

        reachable = d.pop("reachable")

        missing = cast(list[str], d.pop("missing"))


        storage_classes = cast(list[str], d.pop("storage_classes"))


        runtime_classes = cast(list[str], d.pop("runtime_classes"))


        warnings = []
        _warnings = d.pop("warnings")
        for warnings_item_data in (_warnings):
            warnings_item = K8SCredentialWarning.from_dict(warnings_item_data)



            warnings.append(warnings_item)


        checked_at = isoparse(d.pop("checked_at"))




        version = d.pop("version", UNSET)

        error = d.pop("error", UNSET)

        k8s_credential_check = cls(
            ok=ok,
            reachable=reachable,
            missing=missing,
            storage_classes=storage_classes,
            runtime_classes=runtime_classes,
            warnings=warnings,
            checked_at=checked_at,
            version=version,
            error=error,
        )


        k8s_credential_check.additional_properties = d
        return k8s_credential_check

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
