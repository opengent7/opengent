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
    - `opensandbox`：没有选项（省略或空对象）。
    - `e2b`：`session_cap` 可选（单次运行上限，见该字段）。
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
            session_cap (Union[Unset, str]): `e2b`：一次运行（从创建或恢复起）的上限，Go 时长（例如 `24h`、`90m`、`1h30m`），`0` 表示不限；非 0 时在 1 分钟到 720
                小时之间，且必须长于部署的计划内重启窗口（`sandbox.session_restart_window`，默认 30 分钟），否则返回
                `INVALID_ARGUMENT`（`details.field=sandbox.options`）。省略时按托管方式：`saas`（E2B 云）为部署配置 `sandbox.e2b_session_cap`（默认 24
                小时，E2B Pro），`self-hosted`（E2B Embed、CubeSandbox 等）不限。有上限的目标在上限前计划内重启运行中的实例；生效值见 `capabilities.max_run_seconds`
     """

    team_id: Union[Unset, str] = UNSET
    project_id: Union[Unset, str] = UNSET
    region: Union[Unset, str] = UNSET
    session_cap: Union[Unset, str] = UNSET





    def to_dict(self) -> dict[str, Any]:
        team_id = self.team_id

        project_id = self.project_id

        region = self.region

        session_cap = self.session_cap


        field_dict: dict[str, Any] = {}

        field_dict.update({
        })
        if team_id is not UNSET:
            field_dict["team_id"] = team_id
        if project_id is not UNSET:
            field_dict["project_id"] = project_id
        if region is not UNSET:
            field_dict["region"] = region
        if session_cap is not UNSET:
            field_dict["session_cap"] = session_cap

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        d = dict(src_dict)
        team_id = d.pop("team_id", UNSET)

        project_id = d.pop("project_id", UNSET)

        region = d.pop("region", UNSET)

        session_cap = d.pop("session_cap", UNSET)

        sandbox_target_options = cls(
            team_id=team_id,
            project_id=project_id,
            region=region,
            session_cap=session_cap,
        )

        return sandbox_target_options

