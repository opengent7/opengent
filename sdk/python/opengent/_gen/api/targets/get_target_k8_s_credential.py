from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.k8s_credential import K8SCredential
from ...types import UNSET, Response


def _get_kwargs(
    target: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/targets/{target}/k8s-credential".format(target=target,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, K8SCredential]]:
    if response.status_code == 200:
        response_200 = K8SCredential.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, K8SCredential]]:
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
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, K8SCredential]]:
    """ 查看 K8s API 直连凭据

     租户管理员（需求文档 §8.3.1 模式 B）。只返回 API Server 地址、Token 末 4 位与最近一次校验结果，不返回凭据本身。
    `check.warnings` 是不影响凭据健康的告警（`message` 按 `Accept-Language` 本地化）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（目标不存在或尚未填写凭据）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, K8SCredential]]
     """


    kwargs = _get_kwargs(
        target=target,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, K8SCredential]]:
    """ 查看 K8s API 直连凭据

     租户管理员（需求文档 §8.3.1 模式 B）。只返回 API Server 地址、Token 末 4 位与最近一次校验结果，不返回凭据本身。
    `check.warnings` 是不影响凭据健康的告警（`message` 按 `Accept-Language` 本地化）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（目标不存在或尚未填写凭据）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, K8SCredential]
     """


    return sync_detailed(
        target=target,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, K8SCredential]]:
    """ 查看 K8s API 直连凭据

     租户管理员（需求文档 §8.3.1 模式 B）。只返回 API Server 地址、Token 末 4 位与最近一次校验结果，不返回凭据本身。
    `check.warnings` 是不影响凭据健康的告警（`message` 按 `Accept-Language` 本地化）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（目标不存在或尚未填写凭据）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, K8SCredential]]
     """


    kwargs = _get_kwargs(
        target=target,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, K8SCredential]]:
    """ 查看 K8s API 直连凭据

     租户管理员（需求文档 §8.3.1 模式 B）。只返回 API Server 地址、Token 末 4 位与最近一次校验结果，不返回凭据本身。
    `check.warnings` 是不影响凭据健康的告警（`message` 按 `Accept-Language` 本地化）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（目标不存在或尚未填写凭据）。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, K8SCredential]
     """


    return (await asyncio_detailed(
        target=target,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
