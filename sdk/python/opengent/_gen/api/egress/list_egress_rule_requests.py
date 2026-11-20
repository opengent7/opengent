from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.egress_rule_request_list import EgressRuleRequestList
from ...models.error_body import ErrorBody
from ...models.list_egress_rule_requests_status import ListEgressRuleRequestsStatus
from ...types import UNSET, Response, Unset


def _get_kwargs(
    *,
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListEgressRuleRequestsStatus] = UNSET,
    include_total: Union[Unset, bool] = False,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    params: dict[str, Any] = {}

    params["page_size"] = page_size

    params["page_token"] = page_token

    params["project_id"] = project_id

    json_status: Union[Unset, str] = UNSET
    if not isinstance(status, Unset):
        json_status = status.value

    params["status"] = json_status

    params["include_total"] = include_total


    params = {k: v for k, v in params.items() if v is not UNSET and v is not None}


    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/egress-rule-requests",
        "params": params,
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[EgressRuleRequestList, ErrorBody]]:
    if response.status_code == 200:
        response_200 = EgressRuleRequestList.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[EgressRuleRequestList, ErrorBody]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListEgressRuleRequestsStatus] = UNSET,
    include_total: Union[Unset, bool] = False,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRuleRequestList, ErrorBody]]:
    """ 出站放行申请

     不指定 `project_id` 时返回全部申请（租户管理员）；指定时返回该项目的申请（项目成员可以查看；租户安全策略 `hide_tenant_egress_rules`
    开启时，不能管理出站的调用者看不到指向租户级规则的 `rule_id`）。最新的在前，游标分页；`include_total=true` 时另外返回符合筛选条件的总数
    `total`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（`page_token` 无效）。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        project_id (Union[Unset, str]):
        status (Union[Unset, ListEgressRuleRequestsStatus]):
        include_total (Union[Unset, bool]):  Default: False.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRuleRequestList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
project_id=project_id,
status=status,
include_total=include_total,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListEgressRuleRequestsStatus] = UNSET,
    include_total: Union[Unset, bool] = False,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRuleRequestList, ErrorBody]]:
    """ 出站放行申请

     不指定 `project_id` 时返回全部申请（租户管理员）；指定时返回该项目的申请（项目成员可以查看；租户安全策略 `hide_tenant_egress_rules`
    开启时，不能管理出站的调用者看不到指向租户级规则的 `rule_id`）。最新的在前，游标分页；`include_total=true` 时另外返回符合筛选条件的总数
    `total`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（`page_token` 无效）。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        project_id (Union[Unset, str]):
        status (Union[Unset, ListEgressRuleRequestsStatus]):
        include_total (Union[Unset, bool]):  Default: False.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRuleRequestList, ErrorBody]
     """


    return sync_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
project_id=project_id,
status=status,
include_total=include_total,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListEgressRuleRequestsStatus] = UNSET,
    include_total: Union[Unset, bool] = False,
    x_open_gent_tenant: str,

) -> Response[Union[EgressRuleRequestList, ErrorBody]]:
    """ 出站放行申请

     不指定 `project_id` 时返回全部申请（租户管理员）；指定时返回该项目的申请（项目成员可以查看；租户安全策略 `hide_tenant_egress_rules`
    开启时，不能管理出站的调用者看不到指向租户级规则的 `rule_id`）。最新的在前，游标分页；`include_total=true` 时另外返回符合筛选条件的总数
    `total`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（`page_token` 无效）。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        project_id (Union[Unset, str]):
        status (Union[Unset, ListEgressRuleRequestsStatus]):
        include_total (Union[Unset, bool]):  Default: False.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[EgressRuleRequestList, ErrorBody]]
     """


    kwargs = _get_kwargs(
        page_size=page_size,
page_token=page_token,
project_id=project_id,
status=status,
include_total=include_total,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    page_size: Union[Unset, int] = 50,
    page_token: Union[Unset, str] = UNSET,
    project_id: Union[Unset, str] = UNSET,
    status: Union[Unset, ListEgressRuleRequestsStatus] = UNSET,
    include_total: Union[Unset, bool] = False,
    x_open_gent_tenant: str,

) -> Optional[Union[EgressRuleRequestList, ErrorBody]]:
    """ 出站放行申请

     不指定 `project_id` 时返回全部申请（租户管理员）；指定时返回该项目的申请（项目成员可以查看；租户安全策略 `hide_tenant_egress_rules`
    开启时，不能管理出站的调用者看不到指向租户级规则的 `rule_id`）。最新的在前，游标分页；`include_total=true` 时另外返回符合筛选条件的总数
    `total`。错误码：`PERMISSION_DENIED`、`NOT_FOUND`、`INVALID_ARGUMENT`（`page_token` 无效）。

    Args:
        page_size (Union[Unset, int]):  Default: 50.
        page_token (Union[Unset, str]):
        project_id (Union[Unset, str]):
        status (Union[Unset, ListEgressRuleRequestsStatus]):
        include_total (Union[Unset, bool]):  Default: False.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[EgressRuleRequestList, ErrorBody]
     """


    return (await asyncio_detailed(
        client=client,
page_size=page_size,
page_token=page_token,
project_id=project_id,
status=status,
include_total=include_total,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
