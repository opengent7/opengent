from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_rule_list import EgressRuleList
from ...models.error_body import ErrorBody
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["project_id"] = project_id


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/egress-rules",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressRuleList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EgressRuleList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressRuleList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRuleList, ErrorBody]]:
    """ 出站规则

     不指定 `project_id` 时返回租户级与全部项目级规则（租户管理员）；指定时返回该项目适用的规则（租户级 + 该项目，
    项目成员可以查看）。租户安全策略 `hide_tenant_egress_rules` 开启时，不能管理租户级规则的调用者按项目列出时只得到该项目
    自己的规则（第 197 项）。出站默认拒绝，只放行白名单；拒绝规则优先（需求文档 §8.6.7）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRuleList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRuleList, ErrorBody]]:
    """ 出站规则

     不指定 `project_id` 时返回租户级与全部项目级规则（租户管理员）；指定时返回该项目适用的规则（租户级 + 该项目，
    项目成员可以查看）。租户安全策略 `hide_tenant_egress_rules` 开启时，不能管理租户级规则的调用者按项目列出时只得到该项目
    自己的规则（第 197 项）。出站默认拒绝，只放行白名单；拒绝规则优先（需求文档 §8.6.7）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRuleList, ErrorBody]
     """


    return sync_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRuleList, ErrorBody]]:
    """ 出站规则

     不指定 `project_id` 时返回租户级与全部项目级规则（租户管理员）；指定时返回该项目适用的规则（租户级 + 该项目，
    项目成员可以查看）。租户安全策略 `hide_tenant_egress_rules` 开启时，不能管理租户级规则的调用者按项目列出时只得到该项目
    自己的规则（第 197 项）。出站默认拒绝，只放行白名单；拒绝规则优先（需求文档 §8.6.7）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRuleList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    project_id: Union[Unset, str] = UNSET,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRuleList, ErrorBody]]:
    """ 出站规则

     不指定 `project_id` 时返回租户级与全部项目级规则（租户管理员）；指定时返回该项目适用的规则（租户级 + 该项目，
    项目成员可以查看）。租户安全策略 `hide_tenant_egress_rules` 开启时，不能管理租户级规则的调用者按项目列出时只得到该项目
    自己的规则（第 197 项）。出站默认拒绝，只放行白名单；拒绝规则优先（需求文档 §8.6.7）。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        project_id (Union[Unset, str]):
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRuleList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
project_id=project_id,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
