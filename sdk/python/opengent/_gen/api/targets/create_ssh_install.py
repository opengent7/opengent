from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.ssh_install import SSHInstall
from ...models.ssh_install_request import SSHInstallRequest
from ...types import UNSET, Response, Unset


def _get_kwargs(
    target: str,
    *,
    body: SSHInstallRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant

    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/targets/{target}/ssh-installs".format(target=target,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SSHInstall]]:
    if response.status_code == 202:
        response_202 = SSHInstall.from_dict(response.json())



        return response_202

    if response.status_code == 400:
        response_400 = ErrorBody.from_dict(response.json())



        return response_400

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if response.status_code == 503:
        response_503 = ErrorBody.from_dict(response.json())



        return response_503

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, SSHInstall]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SSHInstallRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SSHInstall]]:
    """ 经 SSH 代为安装 Node Agent

     租户管理员可为管理员机器安装；成员在开关开启时只能为自己的 SSH 机器安装。平台用提供的 SSH 凭据登录 SSH 主机（`type=ssh`
    的目标），先做预检，再执行与安装命令相同的安装（签发一次性
    注册令牌，经 SSH 会话的标准输入传入，不出现在命令行中），需求文档 §8.5.2。异步执行，返回 `202`，经
    `getSSHInstall` 查看进度与输出。登录用户需要 root 或免密 sudo；主机需要能访问平台地址（下载安装脚本与 Node Agent）。
    凭据以主密钥加密，只在安装期间保存，完成后删除，除非 `keep_credential` 为真（重装与升级时使用）。成员自助路径不能保留凭据，
    并且不保存连接信息（D-092）：主机、端口、用户名与凭据只在本次安装的内存中使用，安装记录中 `host` / `username` 为空、`port` 为 0，
    不复用以前记录的指纹（`host_key_fingerprint` 由客户端从本地给出；省略时首次连接观察到的指纹写入记录供客户端取回）。
    `host_key_fingerprint`（`SHA256:...`）给出时必须与主机一致；省略时信任首次连接的主机密钥并记录下来，之后对同一主机的安装
    必须一致。同一目标同时只能有一个进行中的安装（`409`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（主机是云元数据或链路本地地址）、`INVALI
    D_STATE`（不是 SSH 目标）、`CONFLICT`、`UNAVAILABLE`（平台未启用节点接入或未配置主密钥）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SSHInstallRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SSHInstall]]
     """


    kwargs = _get_kwargs(
        target=target,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SSHInstallRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SSHInstall]]:
    """ 经 SSH 代为安装 Node Agent

     租户管理员可为管理员机器安装；成员在开关开启时只能为自己的 SSH 机器安装。平台用提供的 SSH 凭据登录 SSH 主机（`type=ssh`
    的目标），先做预检，再执行与安装命令相同的安装（签发一次性
    注册令牌，经 SSH 会话的标准输入传入，不出现在命令行中），需求文档 §8.5.2。异步执行，返回 `202`，经
    `getSSHInstall` 查看进度与输出。登录用户需要 root 或免密 sudo；主机需要能访问平台地址（下载安装脚本与 Node Agent）。
    凭据以主密钥加密，只在安装期间保存，完成后删除，除非 `keep_credential` 为真（重装与升级时使用）。成员自助路径不能保留凭据，
    并且不保存连接信息（D-092）：主机、端口、用户名与凭据只在本次安装的内存中使用，安装记录中 `host` / `username` 为空、`port` 为 0，
    不复用以前记录的指纹（`host_key_fingerprint` 由客户端从本地给出；省略时首次连接观察到的指纹写入记录供客户端取回）。
    `host_key_fingerprint`（`SHA256:...`）给出时必须与主机一致；省略时信任首次连接的主机密钥并记录下来，之后对同一主机的安装
    必须一致。同一目标同时只能有一个进行中的安装（`409`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（主机是云元数据或链路本地地址）、`INVALI
    D_STATE`（不是 SSH 目标）、`CONFLICT`、`UNAVAILABLE`（平台未启用节点接入或未配置主密钥）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SSHInstallRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SSHInstall]
     """


    return sync_detailed(
        target=target,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SSHInstallRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, SSHInstall]]:
    """ 经 SSH 代为安装 Node Agent

     租户管理员可为管理员机器安装；成员在开关开启时只能为自己的 SSH 机器安装。平台用提供的 SSH 凭据登录 SSH 主机（`type=ssh`
    的目标），先做预检，再执行与安装命令相同的安装（签发一次性
    注册令牌，经 SSH 会话的标准输入传入，不出现在命令行中），需求文档 §8.5.2。异步执行，返回 `202`，经
    `getSSHInstall` 查看进度与输出。登录用户需要 root 或免密 sudo；主机需要能访问平台地址（下载安装脚本与 Node Agent）。
    凭据以主密钥加密，只在安装期间保存，完成后删除，除非 `keep_credential` 为真（重装与升级时使用）。成员自助路径不能保留凭据，
    并且不保存连接信息（D-092）：主机、端口、用户名与凭据只在本次安装的内存中使用，安装记录中 `host` / `username` 为空、`port` 为 0，
    不复用以前记录的指纹（`host_key_fingerprint` 由客户端从本地给出；省略时首次连接观察到的指纹写入记录供客户端取回）。
    `host_key_fingerprint`（`SHA256:...`）给出时必须与主机一致；省略时信任首次连接的主机密钥并记录下来，之后对同一主机的安装
    必须一致。同一目标同时只能有一个进行中的安装（`409`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（主机是云元数据或链路本地地址）、`INVALI
    D_STATE`（不是 SSH 目标）、`CONFLICT`、`UNAVAILABLE`（平台未启用节点接入或未配置主密钥）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SSHInstallRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SSHInstall]]
     """


    kwargs = _get_kwargs(
        target=target,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: SSHInstallRequest,
    x_open_gent_tenant: str,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, SSHInstall]]:
    """ 经 SSH 代为安装 Node Agent

     租户管理员可为管理员机器安装；成员在开关开启时只能为自己的 SSH 机器安装。平台用提供的 SSH 凭据登录 SSH 主机（`type=ssh`
    的目标），先做预检，再执行与安装命令相同的安装（签发一次性
    注册令牌，经 SSH 会话的标准输入传入，不出现在命令行中），需求文档 §8.5.2。异步执行，返回 `202`，经
    `getSSHInstall` 查看进度与输出。登录用户需要 root 或免密 sudo；主机需要能访问平台地址（下载安装脚本与 Node Agent）。
    凭据以主密钥加密，只在安装期间保存，完成后删除，除非 `keep_credential` 为真（重装与升级时使用）。成员自助路径不能保留凭据，
    并且不保存连接信息（D-092）：主机、端口、用户名与凭据只在本次安装的内存中使用，安装记录中 `host` / `username` 为空、`port` 为 0，
    不复用以前记录的指纹（`host_key_fingerprint` 由客户端从本地给出；省略时首次连接观察到的指纹写入记录供客户端取回）。
    `host_key_fingerprint`（`SHA256:...`）给出时必须与主机一致；省略时信任首次连接的主机密钥并记录下来，之后对同一主机的安装
    必须一致。同一目标同时只能有一个进行中的安装（`409`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`ADDRESS_NOT_ALLOWED`（主机是云元数据或链路本地地址）、`INVALI
    D_STATE`（不是 SSH 目标）、`CONFLICT`、`UNAVAILABLE`（平台未启用节点接入或未配置主密钥）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (SSHInstallRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SSHInstall]
     """


    return (await asyncio_detailed(
        target=target,
client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,
idempotency_key=idempotency_key,

    )).parsed
