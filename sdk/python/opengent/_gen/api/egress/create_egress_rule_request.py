from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_rule_request import EgressRuleRequest
from ...models.egress_rule_request_input import EgressRuleRequestInput
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    body: EgressRuleRequestInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    if not isinstance(idempotency_key, Unset):
        headers["Idempotency-Key"] = idempotency_key

    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/egress-rule-requests",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressRuleRequest, ErrorBody]]:
    if response.status_code == 201:
        response_201 = EgressRuleRequest.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressRuleRequest, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EgressRuleRequestInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRuleRequest, ErrorBody]]:
    """ 提交出站放行申请

     项目管理员为本项目申请租户白名单之外的放行规则（需求文档 §8.6.7）：必须填写理由，可以是临时规则（到期自动失效，
    到期前 1 天提醒）。云元数据地址不接受申请；已被租户白名单覆盖的规则不需要申请（`CONFLICT`，`details.covered`；租户安全策略
    `hide_tenant_egress_rules` 开启时不能管理出站的调用者不做这项检查，申请照常提交）。
    提交后通知本租户的租户管理员（站内信与邮件）；审批前不生效。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleRequestInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRuleRequest, ErrorBody]]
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
    body: EgressRuleRequestInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRuleRequest, ErrorBody]]:
    """ 提交出站放行申请

     项目管理员为本项目申请租户白名单之外的放行规则（需求文档 §8.6.7）：必须填写理由，可以是临时规则（到期自动失效，
    到期前 1 天提醒）。云元数据地址不接受申请；已被租户白名单覆盖的规则不需要申请（`CONFLICT`，`details.covered`；租户安全策略
    `hide_tenant_egress_rules` 开启时不能管理出站的调用者不做这项检查，申请照常提交）。
    提交后通知本租户的租户管理员（站内信与邮件）；审批前不生效。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleRequestInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRuleRequest, ErrorBody]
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
    body: EgressRuleRequestInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRuleRequest, ErrorBody]]:
    """ 提交出站放行申请

     项目管理员为本项目申请租户白名单之外的放行规则（需求文档 §8.6.7）：必须填写理由，可以是临时规则（到期自动失效，
    到期前 1 天提醒）。云元数据地址不接受申请；已被租户白名单覆盖的规则不需要申请（`CONFLICT`，`details.covered`；租户安全策略
    `hide_tenant_egress_rules` 开启时不能管理出站的调用者不做这项检查，申请照常提交）。
    提交后通知本租户的租户管理员（站内信与邮件）；审批前不生效。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleRequestInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRuleRequest, ErrorBody]]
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
    body: EgressRuleRequestInput,
    idempotency_key: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRuleRequest, ErrorBody]]:
    """ 提交出站放行申请

     项目管理员为本项目申请租户白名单之外的放行规则（需求文档 §8.6.7）：必须填写理由，可以是临时规则（到期自动失效，
    到期前 1 天提醒）。云元数据地址不接受申请；已被租户白名单覆盖的规则不需要申请（`CONFLICT`，`details.covered`；租户安全策略
    `hide_tenant_egress_rules` 开启时不能管理出站的调用者不做这项检查，申请照常提交）。
    提交后通知本租户的租户管理员（站内信与邮件）；审批前不生效。
    错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`、`CONFLICT`。

    Args:
        idempotency_key (Union[Unset, str]):  Example: 6f1c2a3e-create-dev.
        x_open_gent_tenant (str):  Example: acme.
        body (EgressRuleRequestInput):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRuleRequest, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
idempotency_key=idempotency_key,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
