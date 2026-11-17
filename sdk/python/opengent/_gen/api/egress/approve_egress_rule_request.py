from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_rule_approval import EgressRuleApproval
from ...models.egress_rule_request import EgressRuleRequest
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    egress_request: str,
    *,
    body: EgressRuleApproval,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/egress-rule-requests/{egress_request}:approve".format(egress_request=egress_request,),
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressRuleRequest, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EgressRuleRequest.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressRuleRequest, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    egress_request: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleApproval,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRuleRequest, ErrorBody]]:
    """ 批准出站放行申请

     租户管理员。按申请的范围创建规则，也可以在批准时修改范围（例如收窄）或升级为租户级规则（`to_tenant`）；规则 60 秒内生效，通知申请人。申请私有地址段时 `private`
    为真，界面应提示风险。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`（已处理）。

    Args:
        egress_request (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleApproval): 均为可选：提供 domain 或 cidr 时替换申请的范围（只能收窄，不能扩大）；to_tenant
            为真时创建租户级规则。字段上限与新增规则相同，超出时返回 `INVALID_ARGUMENT`（`details.field` 为 `domain`、`cidr` 或
            `ports`） Example: {'domain': 'registry.npmjs.org', 'ports': [443], 'expires_at':
            '2026-11-25T08:00:00Z', 'to_tenant': False}.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRuleRequest, ErrorBody]]
     """


    kwargs = _get_kwargs(
        egress_request=egress_request,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    egress_request: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleApproval,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRuleRequest, ErrorBody]]:
    """ 批准出站放行申请

     租户管理员。按申请的范围创建规则，也可以在批准时修改范围（例如收窄）或升级为租户级规则（`to_tenant`）；规则 60 秒内生效，通知申请人。申请私有地址段时 `private`
    为真，界面应提示风险。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`（已处理）。

    Args:
        egress_request (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleApproval): 均为可选：提供 domain 或 cidr 时替换申请的范围（只能收窄，不能扩大）；to_tenant
            为真时创建租户级规则。字段上限与新增规则相同，超出时返回 `INVALID_ARGUMENT`（`details.field` 为 `domain`、`cidr` 或
            `ports`） Example: {'domain': 'registry.npmjs.org', 'ports': [443], 'expires_at':
            '2026-11-25T08:00:00Z', 'to_tenant': False}.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRuleRequest, ErrorBody]
     """


    return sync_detailed(
        egress_request=egress_request,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    egress_request: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleApproval,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRuleRequest, ErrorBody]]:
    """ 批准出站放行申请

     租户管理员。按申请的范围创建规则，也可以在批准时修改范围（例如收窄）或升级为租户级规则（`to_tenant`）；规则 60 秒内生效，通知申请人。申请私有地址段时 `private`
    为真，界面应提示风险。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`（已处理）。

    Args:
        egress_request (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleApproval): 均为可选：提供 domain 或 cidr 时替换申请的范围（只能收窄，不能扩大）；to_tenant
            为真时创建租户级规则。字段上限与新增规则相同，超出时返回 `INVALID_ARGUMENT`（`details.field` 为 `domain`、`cidr` 或
            `ports`） Example: {'domain': 'registry.npmjs.org', 'ports': [443], 'expires_at':
            '2026-11-25T08:00:00Z', 'to_tenant': False}.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRuleRequest, ErrorBody]]
     """


    kwargs = _get_kwargs(
        egress_request=egress_request,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    egress_request: str,
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleApproval,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRuleRequest, ErrorBody]]:
    """ 批准出站放行申请

     租户管理员。按申请的范围创建规则，也可以在批准时修改范围（例如收窄）或升级为租户级规则（`to_tenant`）；规则 60 秒内生效，通知申请人。申请私有地址段时 `private`
    为真，界面应提示风险。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`INVALID_STATE`（已处理）。

    Args:
        egress_request (str):
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleApproval): 均为可选：提供 domain 或 cidr 时替换申请的范围（只能收窄，不能扩大）；to_tenant
            为真时创建租户级规则。字段上限与新增规则相同，超出时返回 `INVALID_ARGUMENT`（`details.field` 为 `domain`、`cidr` 或
            `ports`） Example: {'domain': 'registry.npmjs.org', 'ports': [443], 'expires_at':
            '2026-11-25T08:00:00Z', 'to_tenant': False}.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRuleRequest, ErrorBody]
     """


    return (await asyncio_detailed(
        egress_request=egress_request,
client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
