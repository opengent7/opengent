from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.plan import Plan
from ...models.plan_update import PlanUpdate
from ...types import UNSET, Response, Unset


def _get_kwargs(
    plan: str,
    *,
    body: PlanUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key



    

    

    _kwargs: dict[str, Any] = {
        "method": "patch",
        "url": "/plans/{plan}".format(plan=plan,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, Plan]]:
    if response.status_code == 200:
        response_200 = Plan.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, Plan]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    plan: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: PlanUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Plan]]:
    r""" 修改套餐

     超级管理员（需求文档 §10.2.14\"套餐定义\"）。未提供的字段保持不变；`default_quotas` 整体替换；`max_projects` 为 0
    表示不限。修改对使用该套餐的全部租户立即生效（已有资源不受影响，只影响之后的配额检查）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        plan (str):  Example: pln_default.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (PlanUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Plan]]
     """


    kwargs = _get_kwargs(
        plan=plan,
body=body,
idempotency_key=idempotency_key,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    plan: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: PlanUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Plan]]:
    r""" 修改套餐

     超级管理员（需求文档 §10.2.14\"套餐定义\"）。未提供的字段保持不变；`default_quotas` 整体替换；`max_projects` 为 0
    表示不限。修改对使用该套餐的全部租户立即生效（已有资源不受影响，只影响之后的配额检查）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        plan (str):  Example: pln_default.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (PlanUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Plan]
     """


    return sync_detailed(
        plan=plan,
client=client,
body=body,
idempotency_key=idempotency_key,

    ).parsed

async def asyncio_detailed(
    plan: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: PlanUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Response[Union[ErrorBody, Plan]]:
    r""" 修改套餐

     超级管理员（需求文档 §10.2.14\"套餐定义\"）。未提供的字段保持不变；`default_quotas` 整体替换；`max_projects` 为 0
    表示不限。修改对使用该套餐的全部租户立即生效（已有资源不受影响，只影响之后的配额检查）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        plan (str):  Example: pln_default.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (PlanUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, Plan]]
     """


    kwargs = _get_kwargs(
        plan=plan,
body=body,
idempotency_key=idempotency_key,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    plan: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: PlanUpdate,
    idempotency_key: Union[Unset, str] = UNSET,

) -> Optional[Union[ErrorBody, Plan]]:
    r""" 修改套餐

     超级管理员（需求文档 §10.2.14\"套餐定义\"）。未提供的字段保持不变；`default_quotas` 整体替换；`max_projects` 为 0
    表示不限。修改对使用该套餐的全部租户立即生效（已有资源不受影响，只影响之后的配额检查）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`。

    Args:
        plan (str):  Example: pln_default.
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        body (PlanUpdate):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, Plan]
     """


    return (await asyncio_detailed(
        plan=plan,
client=client,
body=body,
idempotency_key=idempotency_key,

    )).parsed
