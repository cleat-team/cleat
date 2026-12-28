// One entry per row of the supported subset. Built by the emitter only (never run): see
// tests/typescript/typescript_entry_point_schema_test.go.
import { workflow } from "@cleat/ts";
import type { Address, Line } from "./reexport";

interface Order {
  id: string;
  total: number;
  paid: boolean;
  kind: "retail" | "wholesale";
  level?: 1 | 2 | 3;
  tags: string[];
  lines: Array<Line>;
  frozen: readonly string[];
  note: string | null;
  maybe: string | undefined;
  extra: unknown;
  anything: any;
  ship?: Address;
  meta: Record<string, number>;
  nested: { deep: { flag: boolean } };
}

type Alias = { name: string };
interface Box<T> {
  v: T;
}

export const orderStr = workflow(async (_ctx, input: string) => input);
export const orderNum = workflow(async (_ctx, input: number) => input);
export const orderBool = workflow(async (_ctx, input: boolean) => input);
export const orderFull = workflow(async (_ctx, input: Order) => input.id);
export const orderGeneric = workflow<Alias>(async (_ctx, input) => input.name);
export const orderNullable = workflow(async (_ctx, input: Alias | null) => input);
export const orderArray = workflow(async (_ctx, input: Line[]) => input.length);
export const orderOptionalObject = workflow(async (_ctx, input?: { a?: string; b?: number }) => input);
export const orderDefaulted = workflow(async (_ctx, input: { a?: string } = {}) => input);
export const orderEmptyObject = workflow(async (_ctx, input: {}) => input);
export const orderVoid = workflow(async (_ctx, _input: void) => 1);
export const orderNoInput = workflow(async (_ctx) => 1);
export const orderEnumInput = workflow(async (_ctx, input: "a" | "b") => input);
export const orderNumEnum = workflow(async (_ctx, input: 1 | 2) => input);
export const orderRecord = workflow(async (_ctx, input: Record<string, string[]>) => input);
export const orderPartial = workflow(async (_ctx, input: Partial<{ a: string; b: number }>) => input);
export const orderPick = workflow(async (_ctx, input: Pick<Order, "id" | "paid">) => input);
export const orderBox = workflow(async (_ctx, input: Box<string[]>) => input);
export const orderKeyed = workflow(async (_ctx, input: Record<"x" | "y", number>) => input);
