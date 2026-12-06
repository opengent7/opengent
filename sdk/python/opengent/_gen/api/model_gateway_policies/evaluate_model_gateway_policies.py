from http import HTTPStatus
from typing import Any, Optional, Union, cast

import httpx

from ... import errors
from ...client import AuthenticatedClient, Client
from ...models.error_body import ErrorBody
from ...models.evaluate_model_gateway_policies_request import (
    EvaluateModelGatewayPoliciesRequest,
)
from ...models.evaluate_model_gateway_policies_response import (
    EvaluateModelGatewayPoliciesResponse,
)
from ...types import UNSET, Response


def _get_kwargs(
    *,
    body: EvaluateModelGatewayPoliciesRequest,
    x_open_gent_tenant: str,

) -> dict[str, Any]:
    headers: dict[str, Any] = {}
    headers["X-OpenGent-Tenant"] = x_open_gent_tenant



    

    

    _kwargs: dict[str, Any] = {
        "method": "post",
        "url": "/model-gateway/policies:evaluate",
    }

    _kwargs["json"] = body.to_dict()


    headers["Content-Type"] = "application/json"

    _kwargs["headers"] = headers
    return _kwargs



def _parse_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Optional[Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]]:
    if response.status_code == 200:
        response_200 = EvaluateModelGatewayPoliciesResponse.from_dict(response.json())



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


def _build_response(*, client: Union[AuthenticatedClient, Client], response: httpx.Response) -> Response[Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]]:
    return Response(
        status_code=HTTPStatus(response.status_code),
        content=response.content,
        headers=response.headers,
        parsed=_parse_response(client=client, response=response),
    )


def sync_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EvaluateModelGatewayPoliciesRequest,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]]:
    """ 干跑模拟本租户的模型网关策略规则

     租户管理员与审计员（D-127）。以合成的请求元数据与可选瞬态结构指标在纯内存中评估本租户当前全部已启用策略，
    不调用任何上游 LLM，也不保存输入。返回按优先级命中的策略列表与合并后的生效动作。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (EvaluateModelGatewayPoliciesRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = client.get_httpx_client().request(
        **kwargs,
    )

    return _build_response(client=client, response=response)

def sync(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EvaluateModelGatewayPoliciesRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]]:
    """ 干跑模拟本租户的模型网关策略规则

     租户管理员与审计员（D-127）。以合成的请求元数据与可选瞬态结构指标在纯内存中评估本租户当前全部已启用策略，
    不调用任何上游 LLM，也不保存输入。返回按优先级命中的策略列表与合并后的生效动作。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (EvaluateModelGatewayPoliciesRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]
     """


    return sync_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    ).parsed

async def asyncio_detailed(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EvaluateModelGatewayPoliciesRequest,
    x_open_gent_tenant: str,

) -> Response[Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]]:
    """ 干跑模拟本租户的模型网关策略规则

     租户管理员与审计员（D-127）。以合成的请求元数据与可选瞬态结构指标在纯内存中评估本租户当前全部已启用策略，
    不调用任何上游 LLM，也不保存输入。返回按优先级命中的策略列表与合并后的生效动作。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (EvaluateModelGatewayPoliciesRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Response[Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]]
     """


    kwargs = _get_kwargs(
        body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )

    response = await client.get_async_httpx_client().request(
        **kwargs
    )

    return _build_response(client=client, response=response)

async def asyncio(
    *,
    client: Union[AuthenticatedClient, Client],
    body: EvaluateModelGatewayPoliciesRequest,
    x_open_gent_tenant: str,

) -> Optional[Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]]:
    """ 干跑模拟本租户的模型网关策略规则

     租户管理员与审计员（D-127）。以合成的请求元数据与可选瞬态结构指标在纯内存中评估本租户当前全部已启用策略，
    不调用任何上游 LLM，也不保存输入。返回按优先级命中的策略列表与合并后的生效动作。
    错误码：`PERMISSION_DENIED`、`INVALID_ARGUMENT`。

    Args:
        x_open_gent_tenant (str):  Example: acme.
        body (EvaluateModelGatewayPoliciesRequest):

    Raises:
        errors.UnexpectedStatus: If the server returns an undocumented status code and Client.raise_on_unexpected_status is True.
        httpx.TimeoutException: If the request takes longer than Client.timeout.

    Returns:
        Union[ErrorBody, EvaluateModelGatewayPoliciesResponse]
     """


    return (await asyncio_detailed(
        client=client,
body=body,
x_open_gent_tenant=x_open_gent_tenant,

    )).parsed
