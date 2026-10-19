from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.ssh_install import SSHInstall
from ...types import UNSET, Response


def _get_kwargs(
    target: str,
    install: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/targets/{target}/ssh-installs/{install}".format(target=target,install=install,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, SSHInstall]]:
    if response.status_code == 200:
        response_200 = SSHInstall.from_dict(response.json())



        return response_200

    if response.status_code == 401:
        response_401 = ErrorBody.from_dict(response.json())



        return response_401

    if response.status_code == 403:
        response_403 = ErrorBody.from_dict(response.json())



        return response_403

    if response.status_code == 404:
        response_404 = ErrorBody.from_dict(response.json())



        return response_404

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
    install: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, SSHInstall]]:
    """ 查看经 SSH 安装的进度

     租户管理员。返回状态、主机密钥指纹与安装输出的末尾。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        target (str):
        install (str):  Example: ssi_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SSHInstall]]
     """


    kwargs = _get_kwargs(
        target=target,
install=install,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    target: str,
    install: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, SSHInstall]]:
    """ 查看经 SSH 安装的进度

     租户管理员。返回状态、主机密钥指纹与安装输出的末尾。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        target (str):
        install (str):  Example: ssi_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SSHInstall]
     """


    return sync_detailed(
        target=target,
install=install,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    target: str,
    install: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, SSHInstall]]:
    """ 查看经 SSH 安装的进度

     租户管理员。返回状态、主机密钥指纹与安装输出的末尾。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        target (str):
        install (str):  Example: ssi_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, SSHInstall]]
     """


    kwargs = _get_kwargs(
        target=target,
install=install,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    target: str,
    install: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, SSHInstall]]:
    """ 查看经 SSH 安装的进度

     租户管理员。返回状态、主机密钥指纹与安装输出的末尾。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        target (str):
        install (str):  Example: ssi_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, SSHInstall]
     """


    return (await asyncio_detailed(
        target=target,
install=install,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
