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
)

from attrs import define as _attrs_define
from attrs import field as _attrs_field

from ..types import UNSET, Unset

T = TypeVar("T", bound="SandboxTargetOptions")



@_attrs_define
class SandboxTargetOptions:
    """ 按驱动校验的非机密选项（M7-1），创建后不能修改；凭据不得放在这里（只经 `setTargetSandboxCredential` 写入）。值为 1–100 个字母、数字、`_`、`.` 或 `-`。
    - `opensandbox`、`e2b`：没有选项（省略或空对象）。
    - `vercel`：`team_id`、`project_id` 必填（Access Token 覆盖整个 team，沙箱按 team + project 寻址）；`region` 可选（Vercel 区域，例如
    `iad1`、`fra1`；为空时使用项目的默认区域，再其次 `iad1`；快照只在所在区域，创建后不能修改）。
    - `daytona`：`region` 可选（为空时使用组织默认区域）。
    其他键返回 `INVALID_ARGUMENT`（`details.field=sandbox.options`）。

        Example:
            {'team_id': 'team_abc123', 'project_id': 'prj_def456'}

        Attributes:
            team_id (Union[Unset, str]): `vercel`：Vercel team ID
            project_id (Union[Unset, str]): `vercel`：Vercel project ID
            region (Union[Unset, str]): `daytona`：Daytona 区域（例如 `us`、`eu`）；`vercel`：Vercel 区域（例如 `iad1`、`fra1`）
     """

    team_id: Union[Unset, str] = UNSET
    project_id: Union[Unset, str] = UNSET
    region: Union[Unset, str] = UNSET





    def to_dict(self) -> dict[str, Any]:
        team_id = self.team_id

        project_id = self.project_id

        region = self.region


        field_dict: dict[str, Any] = {}

        field_dict.update({
        })
        if team_id is not UNSET:
            field_dict["team_id"] = team_id
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if region is not UNSET:
            field_dict["region"] = region

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        team_id = d.pop("team_id", UNSET)

        project_id = d.pop("project_id", UNSET)

        region = d.pop("region", UNSET)

        sandbox_target_options = cls(
            team_id=team_id,
            project_id=project_id,
            region=region,
        )

        return sandbox_target_options

