import type { SuccessResponseJSON } from "openapi-typescript-helpers";

import type { paths } from "./gen/schema";
import type { operations } from "./gen/operations";

type OperationDef = { readonly method: string; readonly path: string };

type OperationOf<D extends OperationDef> = D["path"] extends keyof paths
  ? D["method"] extends keyof paths[D["path"]]
    ? paths[D["path"]][D["method"]]
    : never
  : never;

type ParametersOf<Op> = Op extends { parameters: infer P } ? P : Record<string, never>;
type Location<Op, K extends string> = K extends keyof ParametersOf<Op>
  ? NonNullable<ParametersOf<Op>[K]>
  : never;

type PathArgs<Op> = [Location<Op, "path">] extends [never]
  ? object
  : { path: Location<Op, "path"> };
type QueryArgs<Op> = [Location<Op, "query">] extends [never]
  ? object
  : object extends Location<Op, "query">
    ? { query?: Location<Op, "query"> }
    : { query: Location<Op, "query"> };
type HeaderArgs<Op> = [Location<Op, "header">] extends [never]
  ? { headers?: Record<string, string> }
  : { headers?: Partial<Location<Op, "header">> & Record<string, string> };
type BodyArgs<Op> = Op extends { requestBody: { content: { "application/json": infer B } } }
  ? { body: B }
  : Op extends { requestBody?: { content: { "application/json": infer B } } }
    ? { body?: B }
    : object;

export type CallArgs<Op> = PathArgs<Op> &
  QueryArgs<Op> &
  HeaderArgs<Op> &
  BodyArgs<Op> & { signal?: AbortSignal };

export type CallResult<Op> =
  Op extends Record<string, unknown>
    ? [SuccessResponseJSON<Op>] extends [never]
      ? undefined
      : SuccessResponseJSON<Op>
    : never;

type RequiredKeys<T> = { [K in keyof T]-?: object extends Pick<T, K> ? never : K }[keyof T];

export type ResourceMethod<D extends OperationDef> = [
  RequiredKeys<CallArgs<OperationOf<D>>>,
] extends [never]
  ? (args?: CallArgs<OperationOf<D>>) => Promise<CallResult<OperationOf<D>>>
  : (args: CallArgs<OperationOf<D>>) => Promise<CallResult<OperationOf<D>>>;

type Operations = typeof operations;

export type Resources = {
  [NS in keyof Operations]: {
    [M in keyof Operations[NS]]: Operations[NS][M] extends OperationDef
      ? ResourceMethod<Operations[NS][M]>
      : never;
  };
};

export type ResultOf<
  NS extends keyof Operations,
  M extends keyof Operations[NS],
> = Operations[NS][M] extends OperationDef ? CallResult<OperationOf<Operations[NS][M]>> : never;
