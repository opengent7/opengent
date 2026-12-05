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
from uuid import UUID

from attrs import define as _attrs_define
from attrs import field as _attrs_field
from dateutil.parser import isoparse

from ..models.instance_desired_state import InstanceDesiredState
from ..models.instance_environment_id_status import InstanceEnvironmentIdStatus
from ..models.instance_state import InstanceState
from ..types import UNSET, Unset

if TYPE_CHECKING:
  from ..models.instance_agent_versions import InstanceAgentVersions
  from ..models.instance_egress_warning import InstanceEgressWarning
  from ..models.instance_image_warning import InstanceImageWarning
  from ..models.instance_rebuild_warning import InstanceRebuildWarning
  from ..models.instance_resources import InstanceResources
  from ..models.instance_sandbox import InstanceSandbox
  from ..models.pending_instance_image import PendingInstanceImage





T = TypeVar("T", bound="Instance")



@_attrs_define
class Instance:
    """ 
        Example:
            {'id': 'ins_01j9z3k6x8q2w5e7r9t1y3u5i7', 'revision': 1, 'pinned': False, 'project_id':
                'prj_01j9z3k6x8q2w5e7r9t1y3u5i7', 'owner_id': 'usr_01j9z3k6x8q2w5e7r9t1y3u5i7', 'name': 'my-backend-dev',
                'state': 'running', 'desired_state': 'running', 'instance_class': 'standard-2c4g', 'resources': {'cpu_millis':
                2000, 'memory_bytes': 4294967296, 'disk_bytes': 21474836480}, 'target_id': 'tgt_01j9z3k6x8q2w5e7r9t1y3u5i7',
                'node_id': 'nod_01j9z3k6x8q2w5e7r9t1y3u5i7', 'runtime_version_id': 'rtv_01j9z3k6x8q2w5e7r9t1y3u5i7',
                'status_reason': '', 'status_message': '', 'created_at': '2026-10-11T08:00:00Z', 'updated_at':
                '2026-10-11T08:01:00Z', 'environment_id': 'ea59a095-3a71-56f1-bba3-3f5fb120672c', 'environment_url':
                'https://ins_01j9z3k6x8q2w5e7r9t1y3u5i7.env.example.com', 'environment_id_status': 'confirming',
                'environment_id_pending': True}

        Attributes:
            id (str):
            project_id (str):
            owner_id (str):
            name (str):
            state (InstanceState): 实例状态（需求文档 §5.2），小写下划线形式
            desired_state (InstanceDesiredState):
            instance_class (str):
            resources (InstanceResources):
            runtime_version_id (str):
            status_reason (str): 最近一次失败的原因码，例如
                `NO_CAPACITY`、`NODE_UNAVAILABLE`、`RUNTIME_NOT_READY`、`IMAGE_PREPARE_FAILED`（沙箱平台准备镜像失败）
            status_message (str):
            pinned (bool): 是否已钉住（豁免长期未用回收）
            created_at (datetime.datetime):
            updated_at (datetime.datetime):
            revision (Union[Unset, int]): 同一实例每次持久写入递增的单调版本号，客户端用于丢弃乱序的旧快照与旧事件；滚动升级期间旧版服务端可能省略。
            environment_id (Union[Unset, UUID]): 平台分配的 T3 环境 ID：UUIDv5（OpenGent 固定命名空间，输入为实例 ID），og-init 每次启动 T3 前写入
                `$T3CODE_HOME/userdata/environment-id`。当前版本服务端始终返回该字段；滚动升级期间旧版服务端可能省略，
                缺少时按未采用处理。客户端仍需校验描述符中的 `environmentId` 与之一致。
            environment_url (Union[Unset, str]): 实例的 Gateway 地址 `{scheme}://{instance_id}.{env_domain}`；部署未配置实例域名时省略。
            environment_id_status (Union[Unset, InstanceEnvironmentIdStatus]): T3 是否已采用 `environment_id`：`confirming`
                尚未读到本次运行的描述符，`outdated` 描述符仍是旧 ID
                （需重启或重建以完成升级），`applied` 已采用。平台尚未完成环境 ID 发布或旧版服务端省略该字段时按 `confirming` 处理。
            environment_id_pending (Union[Unset, bool]): 为 `true` 时（`environment_id_status` 不是 `applied`）客户端不得以该环境 ID
                自动连接实例。当前版本服务端始终返回该字段；旧版平台省略该字段时按 `true` 处理（判断已采用须显式检查 `environment_id_status == applied`）。
            target_id (Union[Unset, str]):
            node_id (Union[Unset, str]):
            pending_runtime_version_id (Union[Unset, str]): 待生效的 Runtime 版本（`:upgrade` 后，休眠或停止的实例下次启动时生效）
            custom_image_id (Union[Unset, str]): 实例使用的自定义镜像；使用平台标准镜像时省略
            custom_image_build_id (Union[Unset, str]): 实例使用的自定义镜像构建（按 digest 固定的产物）；使用平台标准镜像时省略
            pending_image (Union[Unset, PendingInstanceImage]): 待生效的镜像变更（`:upgrade` 换镜像、镜像发布新修订、Runtime
                被拉黑时回退到标准镜像），下次启动时生效；没有时省略。
                自定义镜像在目标 Runtime 版本上还没有可用构建时保留当前版本与镜像，变更继续待生效。
            image_warning (Union[Unset, InstanceImageWarning]): 最近一次镜像警告（与事件流中的 `instance.warning`
                相同，保存在实例上，离线的客户端也能看到）；没有时省略。目前只有
                `custom_image_unavailable`：实例使用的自定义镜像在推荐的 Runtime 版本上无法及时就绪（Runtime 被拉黑），平台改为在下次
                启动时使用标准镜像（`pending_image.custom_image_id` 为 null，启动后 `custom_image_id` 省略）。实例再次换到自定义镜像
                （`:upgrade` 指定 `custom_image_id` 等记录了换到自定义镜像的待生效变更，或启动时换上自定义镜像）时清除。实例可见的角色（含所有者）都能读取。
            egress_warning (Union[Unset, InstanceEgressWarning]): 最近一次出站策略警告（D-084，确认事项 117；与 `image_warning` 相同，除了经事件流
                `instance.warning` 推送也保存在实例上，离线的
                客户端与不能读审计的角色也能看到原因）。只出现在 `egress=platform` 的沙箱目标上：`egress_policy_fallback`（收紧后的策略
                60 秒内没能下发，实例暂时只能访问平台地址，`reason=tighten_timeout`）、`egress_policy_unenforced`（只放行平台地址的策略也
                没能下发，实例已被停止，`reason=minimal_policy_failed`）。策略重新下发成功（含下次启动时随创建 / 恢复下发）时清除；没有时省略。
            rebuild_warning (Union[Unset, InstanceRebuildWarning]): 最近一次重建数据保护的结果（D-079，t3code#57；与
                `image_warning`、`egress_warning` 相同，除了经事件流 `instance.warning`
                推送也保存在实例上，离线的客户端也能看到）。重建被拒绝、没有删除任何数据时写入（操作与实例原因为 `DATA_NOT_PROTECTED` 或
                `SNAPSHOT_FALLBACK_NOT_CONFIRMED`）：`reason=confirmation_required` 表示可以从 `snapshot_id`（完成于
                `snapshot_completed_at`）
                恢复到新的一组卷，客户端据此提示"从某时刻的快照恢复"，确认后再次 `:rebuild` 并带 `confirm_snapshot_fallback=true`
                （快照之后的写入留在原卷中）；`no_snapshot`（没有可恢复的快照）与 `volumes_not_retained`（目标删除沙箱时无法保留原卷）需要
                管理员人工导出或修复。发起新的重建（任何入口）或重建成功时清除；没有时省略。实例可见的角色（含所有者）都能读取。
            agent_versions (Union[Unset, InstanceAgentVersions]): 成员为实例选择的内置 Agent 版本（第 249 项）：键是 Agent 的 key（`claude-
                code`、`codex`），值是已发布的版本号；空字符串表示不选择。
            delete_after (Union[Unset, datetime.datetime]): 处于 `delete_pending` 时，宽限期到期的时间
            keep_awake_until (Union[Unset, datetime.datetime]): 保持唤醒的截止时间；未设置时缺省（早于当前时间表示已过期）
            last_active_at (Union[Unset, datetime.datetime]): 最近一次经 Gateway 访问或被判定为活跃的时间（空闲判定的起点）；从未访问时缺省
            capability_restart_required_at (Union[Unset, datetime.datetime]): 运行中实例存在需要重启才能生效或清理旧明文凭据的能力/MCP
                变更时的标记时间（重启完成后清除，D-126）
            hibernate_at (Union[Unset, datetime.datetime]): 按生效存活时间预计自动休眠的时间（只对运行中的实例给出；不自动休眠时缺省）。实例内仍在使用时会推迟（spec-
                lifecycle-policy）
            reclaim_at (Union[Unset, datetime.datetime]): 按生效策略预计长期未用回收的时间（只对休眠或停止、未钉住的实例给出）。回收前的提醒晚发时实际回收会推迟（D-064）
            session_deadline (Union[Unset, datetime.datetime]): 沙箱平台上当前这次运行（会话）的硬上限（M7-5）：E2B Pro 与 Vercel 一次会话最长 24
                小时，到时平台暂停或停止沙箱。
                只对运行中、位于有会话上限的沙箱目标上的实例给出；控制面每分钟检查，实例转为运行后最多几分钟才出现。
            planned_restart_at (Union[Unset, datetime.datetime]): 会话上限前的计划内重启（M7-5）从这一时刻起、在实例空闲时进行（`session_deadline` 前 30
                分钟起，按实例错开最多
                10 分钟，部署可配置）；一直不空闲时在上限前 5 分钟（部署可配置）排空后强制重启，并给所有者发实例警告
                `platform_session_limit`。重启期间实例为 `restarting`，数据保留（E2B 为暂停 + 恢复，Vercel 为停止快照 + 冷启动，
                运行中的进程会重启）。与 `session_deadline` 同时给出；最迟的强制重启时间见 `forced_restart_at`。
            forced_restart_at (Union[Unset, datetime.datetime]): 实例一直不空闲时，计划内重启最迟在这一时刻排空后强制进行（M7-5）：`session_deadline`
                减去部署配置的强制余量
                （`sandbox.session_force_margin`，默认 5 分钟）。与 `session_deadline`、`planned_restart_at` 同时给出。
            sandbox (Union[Unset, InstanceSandbox]): 实例所在沙箱平台目标对成员可见的提示（只对位于沙箱目标（`type=sandbox`）上的实例给出，其他实例省略）。按目标驱动的能力
                计算，不暴露目标的其他配置：目标未分配给实例所在项目、成员无权查看目标时也给出。实例可见的角色（含所有者）都能读取。
            wake_estimate_seconds (Union[Unset, int]): 预计唤醒耗时（秒，客户端融合方案 6.13 W2）：同一目标、同一唤醒方式（冷 / 热）最近 5 次成功且未等待容量的唤醒，
                从发起到运行的耗时中位数。只对 `hibernated`、`waking` 且样本不少于 3 条的实例给出；只作参考，不是倒计时。
                 Example: 12.
            archive_expires_at (Union[Unset, datetime.datetime]): 处于 `archived` 时，保留期截止的时间；之后实例与回收快照被清除
     """

    id: str
    project_id: str
    owner_id: str
    name: str
    state: InstanceState
    desired_state: InstanceDesiredState
    instance_class: str
    resources: 'InstanceResources'
    runtime_version_id: str
    status_reason: str
    status_message: str
    pinned: bool
    created_at: datetime.datetime
    updated_at: datetime.datetime
    revision: Union[Unset, int] = UNSET
    environment_id: Union[Unset, UUID] = UNSET
    environment_url: Union[Unset, str] = UNSET
    environment_id_status: Union[Unset, InstanceEnvironmentIdStatus] = UNSET
    environment_id_pending: Union[Unset, bool] = UNSET
    target_id: Union[Unset, str] = UNSET
    node_id: Union[Unset, str] = UNSET
    pending_runtime_version_id: Union[Unset, str] = UNSET
    custom_image_id: Union[Unset, str] = UNSET
    custom_image_build_id: Union[Unset, str] = UNSET
    pending_image: Union[Unset, 'PendingInstanceImage'] = UNSET
    image_warning: Union[Unset, 'InstanceImageWarning'] = UNSET
    egress_warning: Union[Unset, 'InstanceEgressWarning'] = UNSET
    rebuild_warning: Union[Unset, 'InstanceRebuildWarning'] = UNSET
    agent_versions: Union[Unset, 'InstanceAgentVersions'] = UNSET
    delete_after: Union[Unset, datetime.datetime] = UNSET
    keep_awake_until: Union[Unset, datetime.datetime] = UNSET
    last_active_at: Union[Unset, datetime.datetime] = UNSET
    capability_restart_required_at: Union[Unset, datetime.datetime] = UNSET
    hibernate_at: Union[Unset, datetime.datetime] = UNSET
    reclaim_at: Union[Unset, datetime.datetime] = UNSET
    session_deadline: Union[Unset, datetime.datetime] = UNSET
    planned_restart_at: Union[Unset, datetime.datetime] = UNSET
    forced_restart_at: Union[Unset, datetime.datetime] = UNSET
    sandbox: Union[Unset, 'InstanceSandbox'] = UNSET
    wake_estimate_seconds: Union[Unset, int] = UNSET
    archive_expires_at: Union[Unset, datetime.datetime] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.instance_agent_versions import InstanceAgentVersions
        from ..models.instance_egress_warning import InstanceEgressWarning
        from ..models.instance_image_warning import InstanceImageWarning
        from ..models.instance_rebuild_warning import InstanceRebuildWarning
        from ..models.instance_resources import InstanceResources
        from ..models.instance_sandbox import InstanceSandbox
        from ..models.pending_instance_image import PendingInstanceImage
        id = self.id

        project_id = self.project_id

        owner_id = self.owner_id

        name = self.name

        state = self.state.value

        desired_state = self.desired_state.value

        instance_class = self.instance_class

        resources = self.resources.to_dict()

        runtime_version_id = self.runtime_version_id

        status_reason = self.status_reason

        status_message = self.status_message

        pinned = self.pinned

        created_at = self.created_at.isoformat()

        updated_at = self.updated_at.isoformat()

        revision = self.revision

        environment_id: Union[Unset, str] = UNSET
        if not isinstance(self.environment_id, Unset):
            environment_id = str(self.environment_id)

        environment_url = self.environment_url

        environment_id_status: Union[Unset, str] = UNSET
        if not isinstance(self.environment_id_status, Unset):
            environment_id_status = self.environment_id_status.value


        environment_id_pending = self.environment_id_pending

        target_id = self.target_id

        node_id = self.node_id

        pending_runtime_version_id = self.pending_runtime_version_id

        custom_image_id = self.custom_image_id

        custom_image_build_id = self.custom_image_build_id

        pending_image: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.pending_image, Unset):
            pending_image = self.pending_image.to_dict()

        image_warning: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.image_warning, Unset):
            image_warning = self.image_warning.to_dict()

        egress_warning: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.egress_warning, Unset):
            egress_warning = self.egress_warning.to_dict()

        rebuild_warning: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.rebuild_warning, Unset):
            rebuild_warning = self.rebuild_warning.to_dict()

        agent_versions: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.agent_versions, Unset):
            agent_versions = self.agent_versions.to_dict()

        delete_after: Union[Unset, str] = UNSET
        if not isinstance(self.delete_after, Unset):
            delete_after = self.delete_after.isoformat()

        keep_awake_until: Union[Unset, str] = UNSET
        if not isinstance(self.keep_awake_until, Unset):
            keep_awake_until = self.keep_awake_until.isoformat()

        last_active_at: Union[Unset, str] = UNSET
        if not isinstance(self.last_active_at, Unset):
            last_active_at = self.last_active_at.isoformat()

        capability_restart_required_at: Union[Unset, str] = UNSET
        if not isinstance(self.capability_restart_required_at, Unset):
            capability_restart_required_at = self.capability_restart_required_at.isoformat()

        hibernate_at: Union[Unset, str] = UNSET
        if not isinstance(self.hibernate_at, Unset):
            hibernate_at = self.hibernate_at.isoformat()

        reclaim_at: Union[Unset, str] = UNSET
        if not isinstance(self.reclaim_at, Unset):
            reclaim_at = self.reclaim_at.isoformat()

        session_deadline: Union[Unset, str] = UNSET
        if not isinstance(self.session_deadline, Unset):
            session_deadline = self.session_deadline.isoformat()

        planned_restart_at: Union[Unset, str] = UNSET
        if not isinstance(self.planned_restart_at, Unset):
            planned_restart_at = self.planned_restart_at.isoformat()

        forced_restart_at: Union[Unset, str] = UNSET
        if not isinstance(self.forced_restart_at, Unset):
            forced_restart_at = self.forced_restart_at.isoformat()

        sandbox: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.sandbox, Unset):
            sandbox = self.sandbox.to_dict()

        wake_estimate_seconds = self.wake_estimate_seconds

        archive_expires_at: Union[Unset, str] = UNSET
        if not isinstance(self.archive_expires_at, Unset):
            archive_expires_at = self.archive_expires_at.isoformat()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "id": id,
            "project_id": project_id,
            "owner_id": owner_id,
            "name": name,
            "state": state,
            "desired_state": desired_state,
            "instance_class": instance_class,
            "resources": resources,
            "runtime_version_id": runtime_version_id,
            "status_reason": status_reason,
            "status_message": status_message,
            "pinned": pinned,
            "created_at": created_at,
            "updated_at": updated_at,
        })
        if revision is not UNSET:
            field_dict["revision"] = revision
        if environment_id is not UNSET:
            field_dict["environment_id"] = environment_id
        if environment_url is not UNSET:
            field_dict["environment_url"] = environment_url
        if environment_id_status is not UNSET:
            field_dict["environment_id_status"] = environment_id_status
        if environment_id_pending is not UNSET:
            field_dict["environment_id_pending"] = environment_id_pending
        if target_id is not UNSET:
            field_dict["target_id"] = target_id
        if node_id is not UNSET:
            field_dict["node_id"] = node_id
        if pending_runtime_version_id is not UNSET:
            field_dict["pending_runtime_version_id"] = pending_runtime_version_id
        if custom_image_id is not UNSET:
            field_dict["custom_image_id"] = custom_image_id
        if custom_image_build_id is not UNSET:
            field_dict["custom_image_build_id"] = custom_image_build_id
        if pending_image is not UNSET:
            field_dict["pending_image"] = pending_image
        if image_warning is not UNSET:
            field_dict["image_warning"] = image_warning
        if egress_warning is not UNSET:
            field_dict["egress_warning"] = egress_warning
        if rebuild_warning is not UNSET:
            field_dict["rebuild_warning"] = rebuild_warning
        if agent_versions is not UNSET:
            field_dict["agent_versions"] = agent_versions
        if delete_after is not UNSET:
            field_dict["delete_after"] = delete_after
        if keep_awake_until is not UNSET:
            field_dict["keep_awake_until"] = keep_awake_until
        if last_active_at is not UNSET:
            field_dict["last_active_at"] = last_active_at
        if capability_restart_required_at is not UNSET:
            field_dict["capability_restart_required_at"] = capability_restart_required_at
        if hibernate_at is not UNSET:
            field_dict["hibernate_at"] = hibernate_at
        if reclaim_at is not UNSET:
            field_dict["reclaim_at"] = reclaim_at
        if session_deadline is not UNSET:
            field_dict["session_deadline"] = session_deadline
        if planned_restart_at is not UNSET:
            field_dict["planned_restart_at"] = planned_restart_at
        if forced_restart_at is not UNSET:
            field_dict["forced_restart_at"] = forced_restart_at
        if sandbox is not UNSET:
            field_dict["sandbox"] = sandbox
        if wake_estimate_seconds is not UNSET:
            field_dict["wake_estimate_seconds"] = wake_estimate_seconds
        if archive_expires_at is not UNSET:
            field_dict["archive_expires_at"] = archive_expires_at

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.instance_agent_versions import InstanceAgentVersions
        from ..models.instance_egress_warning import InstanceEgressWarning
        from ..models.instance_image_warning import InstanceImageWarning
        from ..models.instance_rebuild_warning import InstanceRebuildWarning
        from ..models.instance_resources import InstanceResources
        from ..models.instance_sandbox import InstanceSandbox
        from ..models.pending_instance_image import PendingInstanceImage
        d = dict(src_dict)
        id = d.pop("id")

        project_id = d.pop("project_id")

        owner_id = d.pop("owner_id")

        name = d.pop("name")

        state = InstanceState(d.pop("state"))




        desired_state = InstanceDesiredState(d.pop("desired_state"))




        instance_class = d.pop("instance_class")

        resources = InstanceResources.from_dict(d.pop("resources"))




        runtime_version_id = d.pop("runtime_version_id")

        status_reason = d.pop("status_reason")

        status_message = d.pop("status_message")

        pinned = d.pop("pinned")

        created_at = isoparse(d.pop("created_at"))




        updated_at = isoparse(d.pop("updated_at"))




        revision = d.pop("revision", UNSET)

        _environment_id = d.pop("environment_id", UNSET)
        environment_id: Union[Unset, UUID]
        if isinstance(_environment_id,  Unset):
            environment_id = UNSET
        else:
            environment_id = UUID(_environment_id)




        environment_url = d.pop("environment_url", UNSET)

        _environment_id_status = d.pop("environment_id_status", UNSET)
        environment_id_status: Union[Unset, InstanceEnvironmentIdStatus]
        if isinstance(_environment_id_status,  Unset):
            environment_id_status = UNSET
        else:
            environment_id_status = InstanceEnvironmentIdStatus(_environment_id_status)




        environment_id_pending = d.pop("environment_id_pending", UNSET)

        target_id = d.pop("target_id", UNSET)

        node_id = d.pop("node_id", UNSET)

        pending_runtime_version_id = d.pop("pending_runtime_version_id", UNSET)

        custom_image_id = d.pop("custom_image_id", UNSET)

        custom_image_build_id = d.pop("custom_image_build_id", UNSET)

        _pending_image = d.pop("pending_image", UNSET)
        pending_image: Union[Unset, PendingInstanceImage]
        if isinstance(_pending_image,  Unset):
            pending_image = UNSET
        else:
            pending_image = PendingInstanceImage.from_dict(_pending_image)




        _image_warning = d.pop("image_warning", UNSET)
        image_warning: Union[Unset, InstanceImageWarning]
        if isinstance(_image_warning,  Unset):
            image_warning = UNSET
        else:
            image_warning = InstanceImageWarning.from_dict(_image_warning)




        _egress_warning = d.pop("egress_warning", UNSET)
        egress_warning: Union[Unset, InstanceEgressWarning]
        if isinstance(_egress_warning,  Unset):
            egress_warning = UNSET
        else:
            egress_warning = InstanceEgressWarning.from_dict(_egress_warning)




        _rebuild_warning = d.pop("rebuild_warning", UNSET)
        rebuild_warning: Union[Unset, InstanceRebuildWarning]
        if isinstance(_rebuild_warning,  Unset):
            rebuild_warning = UNSET
        else:
            rebuild_warning = InstanceRebuildWarning.from_dict(_rebuild_warning)




        _agent_versions = d.pop("agent_versions", UNSET)
        agent_versions: Union[Unset, InstanceAgentVersions]
        if isinstance(_agent_versions,  Unset):
            agent_versions = UNSET
        else:
            agent_versions = InstanceAgentVersions.from_dict(_agent_versions)




        _delete_after = d.pop("delete_after", UNSET)
        delete_after: Union[Unset, datetime.datetime]
        if isinstance(_delete_after,  Unset):
            delete_after = UNSET
        else:
            delete_after = isoparse(_delete_after)




        _keep_awake_until = d.pop("keep_awake_until", UNSET)
        keep_awake_until: Union[Unset, datetime.datetime]
        if isinstance(_keep_awake_until,  Unset):
            keep_awake_until = UNSET
        else:
            keep_awake_until = isoparse(_keep_awake_until)




        _last_active_at = d.pop("last_active_at", UNSET)
        last_active_at: Union[Unset, datetime.datetime]
        if isinstance(_last_active_at,  Unset):
            last_active_at = UNSET
        else:
            last_active_at = isoparse(_last_active_at)




        _capability_restart_required_at = d.pop("capability_restart_required_at", UNSET)
        capability_restart_required_at: Union[Unset, datetime.datetime]
        if isinstance(_capability_restart_required_at,  Unset):
            capability_restart_required_at = UNSET
        else:
            capability_restart_required_at = isoparse(_capability_restart_required_at)




        _hibernate_at = d.pop("hibernate_at", UNSET)
        hibernate_at: Union[Unset, datetime.datetime]
        if isinstance(_hibernate_at,  Unset):
            hibernate_at = UNSET
        else:
            hibernate_at = isoparse(_hibernate_at)




        _reclaim_at = d.pop("reclaim_at", UNSET)
        reclaim_at: Union[Unset, datetime.datetime]
        if isinstance(_reclaim_at,  Unset):
            reclaim_at = UNSET
        else:
            reclaim_at = isoparse(_reclaim_at)




        _session_deadline = d.pop("session_deadline", UNSET)
        session_deadline: Union[Unset, datetime.datetime]
        if isinstance(_session_deadline,  Unset):
            session_deadline = UNSET
        else:
            session_deadline = isoparse(_session_deadline)




        _planned_restart_at = d.pop("planned_restart_at", UNSET)
        planned_restart_at: Union[Unset, datetime.datetime]
        if isinstance(_planned_restart_at,  Unset):
            planned_restart_at = UNSET
        else:
            planned_restart_at = isoparse(_planned_restart_at)




        _forced_restart_at = d.pop("forced_restart_at", UNSET)
        forced_restart_at: Union[Unset, datetime.datetime]
        if isinstance(_forced_restart_at,  Unset):
            forced_restart_at = UNSET
        else:
            forced_restart_at = isoparse(_forced_restart_at)




        _sandbox = d.pop("sandbox", UNSET)
        sandbox: Union[Unset, InstanceSandbox]
        if isinstance(_sandbox,  Unset):
            sandbox = UNSET
        else:
            sandbox = InstanceSandbox.from_dict(_sandbox)




        wake_estimate_seconds = d.pop("wake_estimate_seconds", UNSET)

        _archive_expires_at = d.pop("archive_expires_at", UNSET)
        archive_expires_at: Union[Unset, datetime.datetime]
        if isinstance(_archive_expires_at,  Unset):
            archive_expires_at = UNSET
        else:
            archive_expires_at = isoparse(_archive_expires_at)




        instance = cls(
            id=id,
            project_id=project_id,
            owner_id=owner_id,
            name=name,
            state=state,
            desired_state=desired_state,
            instance_class=instance_class,
            resources=resources,
            runtime_version_id=runtime_version_id,
            status_reason=status_reason,
            status_message=status_message,
            pinned=pinned,
            created_at=created_at,
            updated_at=updated_at,
            revision=revision,
            environment_id=environment_id,
            environment_url=environment_url,
            environment_id_status=environment_id_status,
            environment_id_pending=environment_id_pending,
            target_id=target_id,
            node_id=node_id,
            pending_runtime_version_id=pending_runtime_version_id,
            custom_image_id=custom_image_id,
            custom_image_build_id=custom_image_build_id,
            pending_image=pending_image,
            image_warning=image_warning,
            egress_warning=egress_warning,
            rebuild_warning=rebuild_warning,
            agent_versions=agent_versions,
            delete_after=delete_after,
            keep_awake_until=keep_awake_until,
            last_active_at=last_active_at,
            capability_restart_required_at=capability_restart_required_at,
            hibernate_at=hibernate_at,
            reclaim_at=reclaim_at,
            session_deadline=session_deadline,
            planned_restart_at=planned_restart_at,
            forced_restart_at=forced_restart_at,
            sandbox=sandbox,
            wake_estimate_seconds=wake_estimate_seconds,
            archive_expires_at=archive_expires_at,
        )


        instance.additional_properties = d
        return instance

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
