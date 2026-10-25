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
  from ..models.instance_agent_versions import InstanceAgentVersions





T = TypeVar("T", bound="CreateInstanceRequest")



@_attrs_define
class CreateInstanceRequest:
    """ 
        Attributes:
            name (str):
            project_id (str):
            owner_id (Union[Unset, str]): 实例的归属成员。以服务账号调用时必填（需求文档 §6.2），归属成员必须能在该项目中创建实例，配额按归属成员计算；
                以用户身份调用时只能省略或填本人。
            instance_class (Union[Unset, str]): 规格的 key（项目可用的规格之一），默认为租户默认规格
            target_id (Union[Unset, str]): 指定机器（必须是项目可用的机器）；省略时由调度器选择
            custom_image_id (Union[Unset, str]): 选择自定义镜像（项目允许成员选择时；项目管理员与租户管理员总是可以）。省略时依次使用项目默认镜像、租户默认镜像，
                都没有（或已不可选）时使用平台标准镜像（plan-custom-images.md 3.2）。
            use_standard_image (Union[Unset, bool]): 显式选择平台标准镜像、不使用项目 / 租户默认镜像（第 77 项）：项目成员要求项目开启 `standard_image_choice`（与
                `member_image_choice`）；不能与 `custom_image_id` 同时给出
            secret_ids (Union[Unset, list[str]]): 绑定的密钥（规则同 `setInstanceSecretBindings`）
            agent_versions (Union[Unset, InstanceAgentVersions]): 成员为实例选择的内置 Agent 版本（第 249 项）：键是 Agent 的 key（`claude-
                code`、`codex`），值是已发布的版本号；空字符串表示不选择。
     """

    name: str
    project_id: str
    owner_id: Union[Unset, str] = UNSET
    instance_class: Union[Unset, str] = UNSET
    target_id: Union[Unset, str] = UNSET
    custom_image_id: Union[Unset, str] = UNSET
    use_standard_image: Union[Unset, bool] = UNSET
    secret_ids: Union[Unset, list[str]] = UNSET
    agent_versions: Union[Unset, 'InstanceAgentVersions'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_agent_versions import InstanceAgentVersions
        name = self.name

        project_id = self.project_id

        owner_id = self.owner_id

        instance_class = self.instance_class

        target_id = self.target_id

        custom_image_id = self.custom_image_id

        use_standard_image = self.use_standard_image

        secret_ids: Union[Unset, list[str]] = UNSET
        if not isinstance(self.secret_ids, Unset):
            secret_ids = self.secret_ids



        agent_versions: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.agent_versions, Unset):
            agent_versions = self.agent_versions.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "name": name,
            "project_id": project_id,
        })
        if owner_id is not UNSET:
            field_dict["owner_id"] = owner_id
        if instance_class is not UNSET:
            field_dict["instance_class"] = instance_class
        if target_id is not UNSET:
            field_dict["target_id"] = target_id
        if custom_image_id is not UNSET:
            field_dict["custom_image_id"] = custom_image_id
        if use_standard_image is not UNSET:
            field_dict["use_standard_image"] = use_standard_image
        if secret_ids is not UNSET:
            field_dict["secret_ids"] = secret_ids
        if agent_versions is not UNSET:
            field_dict["agent_versions"] = agent_versions

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_agent_versions import InstanceAgentVersions
        d = dict(src_dict)
        name = d.pop("name")

        project_id = d.pop("project_id")

        owner_id = d.pop("owner_id", UNSET)

        instance_class = d.pop("instance_class", UNSET)

        target_id = d.pop("target_id", UNSET)

        custom_image_id = d.pop("custom_image_id", UNSET)

        use_standard_image = d.pop("use_standard_image", UNSET)

        secret_ids = cast(list[str], d.pop("secret_ids", UNSET))


        _agent_versions = d.pop("agent_versions", UNSET)
        agent_versions: Union[Unset, InstanceAgentVersions]
        if isinstance(_agent_versions,  Unset):
            agent_versions = UNSET
        else:
            agent_versions = InstanceAgentVersions.from_dict(_agent_versions)




        create_instance_request = cls(
            name=name,
            project_id=project_id,
            owner_id=owner_id,
            instance_class=instance_class,
            target_id=target_id,
            custom_image_id=custom_image_id,
            use_standard_image=use_standard_image,
            secret_ids=secret_ids,
            agent_versions=agent_versions,
        )


        create_instance_request.additional_properties = d
        return create_instance_request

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
