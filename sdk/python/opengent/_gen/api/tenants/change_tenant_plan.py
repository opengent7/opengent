from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.change_tenant_plan_body import ChangeTenantPlanBody
from ...models.error_body import ErrorBody
from ...models.tenant import Tenant
from ...types import UNSET, Response, Unset


def _get_kwargs(
    tenant: str,
    *,
    body: ChangeTenantPlanBody,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/tenants/{tenant}:change-plan".format(tenant=tenant,),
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
    body: ChangeTenantPlanBody,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Tenant]]:
    """ 切换到自助套餐

     租户管理员把当前租户切换到一个自助套餐（`self_service`），超级管理员设置的配额覆盖保持不变；不涉及计费。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（套餐不存在或不是自助套餐）、`INVALID_STATE`（已是该套餐）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ChangeTenantPlanBody):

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
    body: ChangeTenantPlanBody,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Tenant]]:
    """ 切换到自助套餐

     租户管理员把当前租户切换到一个自助套餐（`self_service`），超级管理员设置的配额覆盖保持不变；不涉及计费。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（套餐不存在或不是自助套餐）、`INVALID_STATE`（已是该套餐）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ChangeTenantPlanBody):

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
    body: ChangeTenantPlanBody,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Tenant]]:
    """ 切换到自助套餐

     租户管理员把当前租户切换到一个自助套餐（`self_service`），超级管理员设置的配额覆盖保持不变；不涉及计费。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（套餐不存在或不是自助套餐）、`INVALID_STATE`（已是该套餐）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ChangeTenantPlanBody):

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
    body: ChangeTenantPlanBody,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Tenant]]:
    """ 切换到自助套餐

     租户管理员把当前租户切换到一个自助套餐（`self_service`），超级管理员设置的配额覆盖保持不变；不涉及计费。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`（套餐不存在或不是自助套餐）、`INVALID_STATE`（已是该套餐）。

    Args:
        tenant (str):  Example: acme.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (ChangeTenantPlanBody):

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
