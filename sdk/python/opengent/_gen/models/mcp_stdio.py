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
  from ..models.mcp_stdio_install import McpStdioInstall
  from ..models.secret_value_ref import SecretValueRef





T = TypeVar("T", bound="McpStdio")



@_attrs_define
class McpStdio:
    """ 
        Attributes:
            command (str):
            args (Union[Unset, list[str]]):
            env (Union[Unset, list['SecretValueRef']]):
            install (Union[Unset, McpStdioInstall]):
     """

    command: str
    args: Union[Unset, list[str]] = UNSET
    env: Union[Unset, list['SecretValueRef']] = UNSET
    install: Union[Unset, 'McpStdioInstall'] = UNSET
    additional_properties: dict[str, Any] = _attrs_field(init=False, factory=dict)





    def to_dict(self) -> dict[str, Any]:
        from ..models.mcp_stdio_install import McpStdioInstall
        from ..models.secret_value_ref import SecretValueRef
        command = self.command

        args: Union[Unset, list[str]] = UNSET
        if not isinstance(self.args, Unset):
            args = self.args



        env: Union[Unset, list[dict[str, Any]]] = UNSET
        if not isinstance(self.env, Unset):
            env = []
            for env_item_data in self.env:
                env_item = env_item_data.to_dict()
                env.append(env_item)



        install: Union[Unset, dict[str, Any]] = UNSET
        if not isinstance(self.install, Unset):
            install = self.install.to_dict()


        field_dict: dict[str, Any] = {}
        field_dict.update(self.additional_properties)
        field_dict.update({
            "command": command,
        })
        if args is not UNSET:
            field_dict["args"] = args
        if env is not UNSET:
            field_dict["env"] = env
        if install is not UNSET:
            field_dict["install"] = install

        return field_dict



    @classmethod
    def from_dict(cls: type[T], src_dict: Mapping[str, Any]) -> T:
        from ..models.mcp_stdio_install import McpStdioInstall
        from ..models.secret_value_ref import SecretValueRef
        d = dict(src_dict)
        command = d.pop("command")

        args = cast(list[str], d.pop("args", UNSET))


        env = []
        _env = d.pop("env", UNSET)
        for env_item_data in (_env or []):
            env_item = SecretValueRef.from_dict(env_item_data)



            env.append(env_item)


        _install = d.pop("install", UNSET)
        install: Union[Unset, McpStdioInstall]
        if isinstance(_install,  Unset):
            install = UNSET
        else:
            install = McpStdioInstall.from_dict(_install)




        mcp_stdio = cls(
            command=command,
            args=args,
            env=env,
            install=install,
        )


        mcp_stdio.additional_properties = d
        return mcp_stdio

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
