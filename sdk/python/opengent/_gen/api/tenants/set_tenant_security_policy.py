from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.tenant import Tenant
from ...models.tenant_security_policy import TenantSecurityPolicy
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    *,
    body: TenantSecurityPolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "put",
        "url": "/tenants/{tenant}/security-policy".format(tenant=tenant,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Tenant]]:
    if response.status_code == 200:
        response_200 = Tenant.from_dict(response.json())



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

    if response.status_code == 409:
        response_409 = ErrorBody.from_dict(response.json())



        return response_409

    if client.raise_on_unexpected_status:
        raise errors.UnexpectedStatus(response.status_code, response.content)
    else:
        return None


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Tenant]]:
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
    body: TenantSecurityPolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Tenant]]:
    """ 设置租户安全策略

     租户管理员（需求文档 §6.8.5）。最低沙箱等级对之后创建的实例生效：实例的沙箱等级取规格与租户最低等级中较强者；
    已有实例保持创建时的等级，重建后按新等级运行。提高最低等级时，本租户不能存在低于该等级的实例规格，否则返回
    `INVALID_STATE`（`details.instance_classes` 列出这些规格），需先修改或删除规格。
    `break_glass_approval` 是受控访问的审批方式（需求文档 §7.3）；省略时保持不变。修改后通知租户全体成员（站内信与邮件）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TenantSecurityPolicy):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Tenant]]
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
    body: TenantSecurityPolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Tenant]]:
    """ 设置租户安全策略

     租户管理员（需求文档 §6.8.5）。最低沙箱等级对之后创建的实例生效：实例的沙箱等级取规格与租户最低等级中较强者；
    已有实例保持创建时的等级，重建后按新等级运行。提高最低等级时，本租户不能存在低于该等级的实例规格，否则返回
    `INVALID_STATE`（`details.instance_classes` 列出这些规格），需先修改或删除规格。
    `break_glass_approval` 是受控访问的审批方式（需求文档 §7.3）；省略时保持不变。修改后通知租户全体成员（站内信与邮件）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TenantSecurityPolicy):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Tenant]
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
    body: TenantSecurityPolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Tenant]]:
    """ 设置租户安全策略

     租户管理员（需求文档 §6.8.5）。最低沙箱等级对之后创建的实例生效：实例的沙箱等级取规格与租户最低等级中较强者；
    已有实例保持创建时的等级，重建后按新等级运行。提高最低等级时，本租户不能存在低于该等级的实例规格，否则返回
    `INVALID_STATE`（`details.instance_classes` 列出这些规格），需先修改或删除规格。
    `break_glass_approval` 是受控访问的审批方式（需求文档 §7.3）；省略时保持不变。修改后通知租户全体成员（站内信与邮件）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TenantSecurityPolicy):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Tenant]]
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
    body: TenantSecurityPolicy,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Tenant]]:
    """ 设置租户安全策略

     租户管理员（需求文档 §6.8.5）。最低沙箱等级对之后创建的实例生效：实例的沙箱等级取规格与租户最低等级中较强者；
    已有实例保持创建时的等级，重建后按新等级运行。提高最低等级时，本租户不能存在低于该等级的实例规格，否则返回
    `INVALID_STATE`（`details.instance_classes` 列出这些规格），需先修改或删除规格。
    `break_glass_approval` 是受控访问的审批方式（需求文档 §7.3）；省略时保持不变。修改后通知租户全体成员（站内信与邮件）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (TenantSecurityPolicy):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Tenant]
     """


    return (await asyncio_detailed(
        tenant=tenant,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
