from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_rule import EgressRule
from ...models.egress_rule_input import EgressRuleInput
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: EgressRuleInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/egress-rules",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressRule, ErrorBody]]:
    if response.status_code == 201:
        response_201 = EgressRule.from_dict(response.json())



        return response_201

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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressRule, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRule, ErrorBody]]:
    """ 新增出站规则

     `project_id` 为空时为租户级规则（租户管理员）；否则为项目级规则：项目管理员可以添加拒绝规则，以及已被租户白名单覆盖的
    放行规则，超出租户白名单的放行规则返回 `EGRESS_APPROVAL_REQUIRED`，需要改为提交申请；租户管理员可以直接添加。
    域名与 `cidr` 二选一，域名支持 `*.` 通配；端口缺省为 80、443。云元数据地址永远不能放行；私有地址段只有显式的 CIDR
    规则才放行（`private` 为真时界面应提示风险）。规则在 60 秒内下发到节点。字段超出上限（按字符计）时返回
    `INVALID_ARGUMENT`，`details.field` 为对应字段（`domain`、`cidr`、`ports`、`description`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`EGRESS_APPROVAL_REQUIRED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRule, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRule, ErrorBody]]:
    """ 新增出站规则

     `project_id` 为空时为租户级规则（租户管理员）；否则为项目级规则：项目管理员可以添加拒绝规则，以及已被租户白名单覆盖的
    放行规则，超出租户白名单的放行规则返回 `EGRESS_APPROVAL_REQUIRED`，需要改为提交申请；租户管理员可以直接添加。
    域名与 `cidr` 二选一，域名支持 `*.` 通配；端口缺省为 80、443。云元数据地址永远不能放行；私有地址段只有显式的 CIDR
    规则才放行（`private` 为真时界面应提示风险）。规则在 60 秒内下发到节点。字段超出上限（按字符计）时返回
    `INVALID_ARGUMENT`，`details.field` 为对应字段（`domain`、`cidr`、`ports`、`description`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`EGRESS_APPROVAL_REQUIRED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRule, ErrorBody]
     """


    return sync_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRule, ErrorBody]]:
    """ 新增出站规则

     `project_id` 为空时为租户级规则（租户管理员）；否则为项目级规则：项目管理员可以添加拒绝规则，以及已被租户白名单覆盖的
    放行规则，超出租户白名单的放行规则返回 `EGRESS_APPROVAL_REQUIRED`，需要改为提交申请；租户管理员可以直接添加。
    域名与 `cidr` 二选一，域名支持 `*.` 通配；端口缺省为 80、443。云元数据地址永远不能放行；私有地址段只有显式的 CIDR
    规则才放行（`private` 为真时界面应提示风险）。规则在 60 秒内下发到节点。字段超出上限（按字符计）时返回
    `INVALID_ARGUMENT`，`details.field` 为对应字段（`domain`、`cidr`、`ports`、`description`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`EGRESS_APPROVAL_REQUIRED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRule, ErrorBody]]
     """


    kwargs = _get_kwargs(
        body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRule, ErrorBody]]:
    """ 新增出站规则

     `project_id` 为空时为租户级规则（租户管理员）；否则为项目级规则：项目管理员可以添加拒绝规则，以及已被租户白名单覆盖的
    放行规则，超出租户白名单的放行规则返回 `EGRESS_APPROVAL_REQUIRED`，需要改为提交申请；租户管理员可以直接添加。
    域名与 `cidr` 二选一，域名支持 `*.` 通配；端口缺省为 80、443。云元数据地址永远不能放行；私有地址段只有显式的 CIDR
    规则才放行（`private` 为真时界面应提示风险）。规则在 60 秒内下发到节点。字段超出上限（按字符计）时返回
    `INVALID_ARGUMENT`，`details.field` 为对应字段（`domain`、`cidr`、`ports`、`description`）。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`EGRESS_APPROVAL_REQUIRED`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRule, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
