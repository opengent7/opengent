from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.get_target_k8s_rbac_response_200 import GetTargetK8SRbacResponse200
from ...types import UNSET, Response


def _get_kwargs(
    target: str,
    *,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "get",
        "url": "/targets/{target}/k8s-rbac".format(target=target,),
    }


    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, GetTargetK8SRbacResponse200]]:
    if response.status_code == 200:
        response_200 = GetTargetK8SRbacResponse200.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, GetTargetK8SRbacResponse200]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, GetTargetK8SRbacResponse200]]:
    """ K8s API 直连的最小权限 RBAC 清单

     租户管理员。返回在集群中执行的清单（命名空间 opengent-system、ServiceAccount、长期 Token Secret、ClusterRole / Role 与绑定），
    与平台逐项校验的权限一致；执行后用 Secret 中的 token 与 ca.crt 填写凭据。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, GetTargetK8SRbacResponse200]]
     """


    kwargs = _get_kwargs(
        target=target,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, GetTargetK8SRbacResponse200]]:
    """ K8s API 直连的最小权限 RBAC 清单

     租户管理员。返回在集群中执行的清单（命名空间 opengent-system、ServiceAccount、长期 Token Secret、ClusterRole / Role 与绑定），
    与平台逐项校验的权限一致；执行后用 Secret 中的 token 与 ca.crt 填写凭据。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, GetTargetK8SRbacResponse200]
     """


    return sync_detailed(
        target=target,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, GetTargetK8SRbacResponse200]]:
    """ K8s API 直连的最小权限 RBAC 清单

     租户管理员。返回在集群中执行的清单（命名空间 opengent-system、ServiceAccount、长期 Token Secret、ClusterRole / Role 与绑定），
    与平台逐项校验的权限一致；执行后用 Secret 中的 token 与 ca.crt 填写凭据。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, GetTargetK8SRbacResponse200]]
     """


    kwargs = _get_kwargs(
        target=target,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    target: str,
    *,
    client: Union[AuthenticatedClient, Client],
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, GetTargetK8SRbacResponse200]]:
    """ K8s API 直连的最小权限 RBAC 清单

     租户管理员。返回在集群中执行的清单（命名空间 opengent-system、ServiceAccount、长期 Token Secret、ClusterRole / Role 与绑定），
    与平台逐项校验的权限一致；执行后用 Secret 中的 token 与 ca.crt 填写凭据。错误码：`PERMISSION_DENIED`、`NOT_FOUND`。

    Args:
        target (str):  Example: tgt_01j9z3k6x8q2w5e7r9t1y3u5i7.
        x_open_gent_tenant (str):  Example: acme.

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, GetTargetK8SRbacResponse200]
     """


    return (await asyncio_detailed(
        target=target,
client=client,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
