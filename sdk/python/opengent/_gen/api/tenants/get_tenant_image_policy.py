from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant_image_policy_view import TenantImagePolicyView
from ...types import UNSET, Response


def _get_kwargs(
    tenant: str,

) -> dict[str, Any]:
    

    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/tenants/{tenant}/image-policy".format(tenant=tenant,),
    }


    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantImagePolicyView]]:
    if response.status_code == 200:
        response_200 = TenantImagePolicyView.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, TenantImagePolicyView]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, TenantImagePolicyView]]:
    """ 租户镜像策略

     自定义镜像的租户策略（plan-custom-images.md 3.1、6.1）：项目自用镜像的修订是否需要租户管理员审批；漏洞扫描的阻断阈值
    （新增层中达到该严重级别的漏洞阻断，`NONE` 表示不阻断）、是否连没有修复版本的漏洞也阻断、是否允许租户管理员豁免。
    `effective` 是叠加平台下限（`platform_floor`，超级管理员设置，租户不能放宽）后实际执行的扫描策略。租户管理员可读写，
    项目管理员可读。镜像开关（2026-10-24）：待审批修订能否先构建、疑似密钥检测范围、在线验证频率、租户公用镜像是否必须
    验证、Runtime 被拉黑时的处理与等待时长、`:upgrade` 时镜像未就绪的处理、修订发布的生效方式；`effective_switches` 是叠加
    平台限制（`switch_floor`）后实际执行的值。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantImagePolicyView]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, TenantImagePolicyView]]:
    """ 租户镜像策略

     自定义镜像的租户策略（plan-custom-images.md 3.1、6.1）：项目自用镜像的修订是否需要租户管理员审批；漏洞扫描的阻断阈值
    （新增层中达到该严重级别的漏洞阻断，`NONE` 表示不阻断）、是否连没有修复版本的漏洞也阻断、是否允许租户管理员豁免。
    `effective` 是叠加平台下限（`platform_floor`，超级管理员设置，租户不能放宽）后实际执行的扫描策略。租户管理员可读写，
    项目管理员可读。镜像开关（2026-10-24）：待审批修订能否先构建、疑似密钥检测范围、在线验证频率、租户公用镜像是否必须
    验证、Runtime 被拉黑时的处理与等待时长、`:upgrade` 时镜像未就绪的处理、修订发布的生效方式；`effective_switches` 是叠加
    平台限制（`switch_floor`）后实际执行的值。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantImagePolicyView]
     """


    return sync_detailed(
        tenant=tenant,
client=client,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Response[Union[ErrorBody, TenantImagePolicyView]]:
    """ 租户镜像策略

     自定义镜像的租户策略（plan-custom-images.md 3.1、6.1）：项目自用镜像的修订是否需要租户管理员审批；漏洞扫描的阻断阈值
    （新增层中达到该严重级别的漏洞阻断，`NONE` 表示不阻断）、是否连没有修复版本的漏洞也阻断、是否允许租户管理员豁免。
    `effective` 是叠加平台下限（`platform_floor`，超级管理员设置，租户不能放宽）后实际执行的扫描策略。租户管理员可读写，
    项目管理员可读。镜像开关（2026-10-24）：待审批修订能否先构建、疑似密钥检测范围、在线验证频率、租户公用镜像是否必须
    验证、Runtime 被拉黑时的处理与等待时长、`:upgrade` 时镜像未就绪的处理、修订发布的生效方式；`effective_switches` 是叠加
    平台限制（`switch_floor`）后实际执行的值。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantImagePolicyView]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],

) -> Optional[Union[ErrorBody, TenantImagePolicyView]]:
    """ 租户镜像策略

     自定义镜像的租户策略（plan-custom-images.md 3.1、6.1）：项目自用镜像的修订是否需要租户管理员审批；漏洞扫描的阻断阈值
    （新增层中达到该严重级别的漏洞阻断，`NONE` 表示不阻断）、是否连没有修复版本的漏洞也阻断、是否允许租户管理员豁免。
    `effective` 是叠加平台下限（`platform_floor`，超级管理员设置，租户不能放宽）后实际执行的扫描策略。租户管理员可读写，
    项目管理员可读。镜像开关（2026-10-24）：待审批修订能否先构建、疑似密钥检测范围、在线验证频率、租户公用镜像是否必须
    验证、Runtime 被拉黑时的处理与等待时长、`:upgrade` 时镜像未就绪的处理、修订发布的生效方式；`effective_switches` 是叠加
    平台限制（`switch_floor`）后实际执行的值。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantImagePolicyView]
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,

    )).parsed
