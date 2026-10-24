from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant_image_policy import TenantImagePolicy
from ...models.tenant_image_policy_view import TenantImagePolicyView
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    *,
    body: TenantImagePolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/tenants/{tenant}/image-policy".format(tenant=tenant,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, TenantImagePolicyView]]:
    if response.status_code == 200:
        response_200 = TenantImagePolicyView.from_dict(response.json())



        return response_200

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
    body: TenantImagePolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TenantImagePolicyView]]:
    """ 设置租户镜像策略

     租户管理员，整体替换。比平台下限宽松的设置（阈值高于下限、下限要求阻断无修复版本的漏洞或禁止豁免时打开对应项）返回
    `INVALID_ARGUMENT`（`details.field` 与 `details.floor`）；平台下限之后被提高时，执行时取两者中更严格的一方。只对之后
    完成的扫描生效，已判定的构建不变（可重新扫描）。镜像开关可以省略，省略的项保持当前值；在线验证频率比平台下限宽松、
    平台不允许时选择 `stay`、等待时长超过平台上限同样返回 `INVALID_ARGUMENT`（`details.field` 与 `details.floor`）。超级管理员
    在平台设置为 `read_only` 时返回 `PERMISSION_DENIED`（`details.reason=super_admin_read_only`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TenantImagePolicy):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantImagePolicyView]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: TenantImagePolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TenantImagePolicyView]]:
    """ 设置租户镜像策略

     租户管理员，整体替换。比平台下限宽松的设置（阈值高于下限、下限要求阻断无修复版本的漏洞或禁止豁免时打开对应项）返回
    `INVALID_ARGUMENT`（`details.field` 与 `details.floor`）；平台下限之后被提高时，执行时取两者中更严格的一方。只对之后
    完成的扫描生效，已判定的构建不变（可重新扫描）。镜像开关可以省略，省略的项保持当前值；在线验证频率比平台下限宽松、
    平台不允许时选择 `stay`、等待时长超过平台上限同样返回 `INVALID_ARGUMENT`（`details.field` 与 `details.floor`）。超级管理员
    在平台设置为 `read_only` 时返回 `PERMISSION_DENIED`（`details.reason=super_admin_read_only`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TenantImagePolicy):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantImagePolicyView]
     """


    return sync_detailed(
        tenant=tenant,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: TenantImagePolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, TenantImagePolicyView]]:
    """ 设置租户镜像策略

     租户管理员，整体替换。比平台下限宽松的设置（阈值高于下限、下限要求阻断无修复版本的漏洞或禁止豁免时打开对应项）返回
    `INVALID_ARGUMENT`（`details.field` 与 `details.floor`）；平台下限之后被提高时，执行时取两者中更严格的一方。只对之后
    完成的扫描生效，已判定的构建不变（可重新扫描）。镜像开关可以省略，省略的项保持当前值；在线验证频率比平台下限宽松、
    平台不允许时选择 `stay`、等待时长超过平台上限同样返回 `INVALID_ARGUMENT`（`details.field` 与 `details.floor`）。超级管理员
    在平台设置为 `read_only` 时返回 `PERMISSION_DENIED`（`details.reason=super_admin_read_only`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TenantImagePolicy):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, TenantImagePolicyView]]
     """


    kwargs = _get_kwargs(
        tenant=tenant,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    tenant: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: TenantImagePolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, TenantImagePolicyView]]:
    """ 设置租户镜像策略

     租户管理员，整体替换。比平台下限宽松的设置（阈值高于下限、下限要求阻断无修复版本的漏洞或禁止豁免时打开对应项）返回
    `INVALID_ARGUMENT`（`details.field` 与 `details.floor`）；平台下限之后被提高时，执行时取两者中更严格的一方。只对之后
    完成的扫描生效，已判定的构建不变（可重新扫描）。镜像开关可以省略，省略的项保持当前值；在线验证频率比平台下限宽松、
    平台不允许时选择 `stay`、等待时长超过平台上限同样返回 `INVALID_ARGUMENT`（`details.field` 与 `details.floor`）。超级管理员
    在平台设置为 `read_only` 时返回 `PERMISSION_DENIED`（`details.reason=super_admin_read_only`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TenantImagePolicy):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, TenantImagePolicyView]
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
