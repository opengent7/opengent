import {
  defineSearchSchema,
  type InferSearch,
  parseBoolean,
  parseStringArray,
  parseTrimmedString,
} from "~/lib/searchParams";

export const instanceSearch = defineSearchSchema((raw) => ({
  project: parseTrimmedString(raw.project),
  state: parseStringArray(raw.state),
  owner: parseTrimmedString(raw.owner),
  target: parseTrimmedString(raw.target),
  target_id: parseTrimmedString(raw.target_id),
  q: parseTrimmedString(raw.q),
  cursor: parseTrimmedString(raw.cursor),
  create: parseBoolean(raw.create),
  template: parseTrimmedString(raw.template),
}));

export type InstanceSearch = InferSearch<typeof instanceSearch>;
