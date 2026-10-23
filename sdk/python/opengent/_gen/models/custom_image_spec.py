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
  from ..models.custom_image_file import CustomImageFile
  from ..models.custom_image_spec_env import CustomImageSpecEnv





T = TypeVar("T", bound="CustomImageSpec")



@_attrs_define
class CustomImageSpec:
    """ 自定义镜像的结构化规范 v1（D-081）。平台按固定顺序渲染 Dockerfile：files → 环境变量脚本 → apt → npm → pip → run →
    平台封口（USER / ENTRYPOINT）。`env` 与 `path_prepend` 写入 `/etc/profile.d/50-opengent-image.sh`（登录 shell 可见）。

        Attributes:
            version (int): 规范版本，目前只有 1 Example: 1.
            apt (Union[Unset, list[str]]): Debian 包（可带 =版本），≤ 100 个
            npm (Union[Unset, list[str]]): 全局 npm 包，`name@version` 或 `@scope/name@version`，≤ 50 个
            pip (Union[Unset, list[str]]): pip 包，`name` 或 `name==version`（可带 [extras]），≤ 50 个
            env (Union[Unset, CustomImageSpecEnv]): 环境变量（≤ 50 个，值 ≤ 4 KiB）；平台保留的变量（PATH、代理、Agent 与模型供应商变量等）不能设置
            path_prepend (Union[Unset, list[str]]): 加到 PATH 前面的绝对路径（在平台包装脚本目录之后），不能位于家目录、工作区与临时目录
            files (Union[Unset, list['CustomImageFile']]): 写入镜像的文件，≤ 100 个
            run (Union[Unset, list[str]]): 构建命令（每条等价于一条以 root 执行的 RUN，bash -eo pipefail），≤ 30 条、每条 ≤ 4 KiB
     """

    version: int
    apt: Union[Unset, list[str]] = UNSET
    npm: Union[Unset, list[str]] = UNSET
    pip: Union[Unset, list[str]] = UNSET
    env: Union[Unset, 'CustomImageSpecEnv'] = UNSET
    path_prepend: Union[Unset, list[str]] = UNSET
    files: Union[Unset, list['CustomImageFile']] = UNSET
    run: Union[Unset, list[str]] = UNSET





    def to_dict(self) -> dict[str, Any]:
        from ..models.custom_image_file import CustomImageFile
        from ..models.custom_image_spec_env import CustomImageSpecEnv
        version = self.version

        apt: Union[Unset, list[str]] = UNSET
        if not isinstance(self.apt, Unset):
            apt = self.apt



        npm: Union[Unset, list[str]] = UNSET
        if not isinstance(self.npm, Unset):
            npm = self.npm



        pip: Union[Unset, list[str]] = UNSET
        if not isinstance(self.pip, Unset):
            pip = self.pip



        env: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.env, Unset):
            env = self.env.to_dict()

        path_prepend: Union[Unset, list[str]] = UNSET
        if not isinstance(self.path_prepend, Unset):
            path_prepend = self.path_prepend



        files: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.files, Unset):
            files = []
            for files_item_data in self.files:
                files_item = files_item_data.to_dict()
                files.append(files_item)



        run: Union[Unset, list[str]] = UNSET
        if not isinstance(self.run, Unset):
            run = self.run




        field_dict: dict[str, Any] = {}

        field_dict.update({
            "version": version,
        })
        if apt is not UNSET:
            field_dict["apt"] = apt
        if npm is not UNSET:
            field_dict["npm"] = npm
        if pip is not UNSET:
            field_dict["pip"] = pip
        if env is not UNSET:
            field_dict["env"] = env
        if path_prepend is not UNSET:
            field_dict["path_prepend"] = path_prepend
        if files is not UNSET:
            field_dict["files"] = files
        if run is not UNSET:
            field_dict["run"] = run

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.custom_image_file import CustomImageFile
        from ..models.custom_image_spec_env import CustomImageSpecEnv
        d = dict(src_dict)
        version = d.pop("version")

        apt = cast(list[str], d.pop("apt", UNSET))


        npm = cast(list[str], d.pop("npm", UNSET))


        pip = cast(list[str], d.pop("pip", UNSET))


        _env = d.pop("env", UNSET)
        env: Union[Unset, CustomImageSpecEnv]
        if isinstance(_env,  Unset):
            env = UNSET
        else:
            env = CustomImageSpecEnv.from_dict(_env)




        path_prepend = cast(list[str], d.pop("path_prepend", UNSET))


        files = []
        _files = d.pop("files", UNSET)
        for files_item_data in (_files or []):
            files_item = CustomImageFile.from_dict(files_item_data)



            files.append(files_item)


        run = cast(list[str], d.pop("run", UNSET))


        custom_image_spec = cls(
            version=version,
            apt=apt,
            npm=npm,
            pip=pip,
            env=env,
            path_prepend=path_prepend,
            files=files,
            run=run,
        )

        return custom_image_spec

