// One entry per unsupported row, plus `supported` as the positive control. Each unsupported entry must be absent from the
// emitted file; `supported` must be present. Never run.
import { workflow } from "@cleat/ts";
import type { Missing } from "./does-not-exist";

enum Color {
  Red = "red",
  Blue = "blue",
}
interface Node {
  next: Node | null;
}
interface Mixed {
  named: string;
  [k: string]: string;
}
interface WithMethod {
  id: string;
  run(): void;
}
class WithPrivate {
  id = "";
  private secret = 1;
}
class WithProtected {
  id = "";
  protected shared = 2;
}
class WithHash {
  id = "";
  #hidden = 3;
}
class WithParamProp {
  constructor(
    public id: string,
    private token: string,
  ) {}
}
type Deep = { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: { a: string } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } } };
type Order = { id: string };

export const supported = workflow(async (_ctx, input: { id: string }) => input.id);
export const bigint = workflow(async (_ctx, input: { n: bigint }) => input.n);
export const sym = workflow(async (_ctx, input: { s: symbol }) => input.s);
export const date = workflow(async (_ctx, input: { when: Date }) => input.when);
export const dateTop = workflow(async (_ctx, input: Date) => input);
export const mapField = workflow(async (_ctx, input: { m: Map<string, string> }) => input.m);
export const tuple = workflow(async (_ctx, input: { t: [string, number] }) => input.t);
export const intersection = workflow(async (_ctx, input: { id: string } & { n: number }) => input);
export const mixedUnion = workflow(async (_ctx, input: { v: string | number }) => input.v);
export const objectUnion = workflow(async (_ctx, input: { id: string } | { n: number }) => input);
export const enumType = workflow(async (_ctx, input: { c: Color }) => input.c);
export const template = workflow(async (_ctx, input: { t: `a-${string}` }) => input.t);
export const typeParam = workflow(async <T,>(_ctx: unknown, input: T) => input);
export const recursive = workflow(async (_ctx, input: Node) => input);
export const tooDeep = workflow(async (_ctx, input: Deep) => input);
export const stringIndexWithNamed = workflow(async (_ctx, input: Mixed) => input);
export const numberIndex = workflow(async (_ctx, input: { [n: number]: string }) => input);
export const unresolvedImport = workflow(async (_ctx, input: Missing) => input);
export const unresolvedNested = workflow(async (_ctx, input: { m: Missing }) => input);
export const unresolvedName = workflow(async (_ctx, input: { m: NotDeclaredAnywhere }) => input);
export const topAny = workflow(async (_ctx, input: any) => input);
export const topUnknown = workflow(async (_ctx, input: unknown) => input);
export const untypedInput = workflow(async (_ctx, input) => input);
export const optionalRequired = workflow(async (_ctx, input?: { id: string }) => input);
export const optionalString = workflow(async (_ctx, input?: string) => input);
export const restOne = workflow(async (_ctx, ...rest: Order[]) => rest);
export const restTuple = workflow(async (...args: [unknown, Order]) => args);
export const recordNever = workflow<Record<string, never>>(async (_ctx, input: Record<string, never>) => input);
export const neverField = workflow(async (_ctx, input: { n: never }) => input);
export const nullTop = workflow(async (_ctx, input: null) => input);
export const undefinedTop = workflow(async (_ctx, input: undefined) => input);
export const literalTrue = workflow(async (_ctx, input: true) => input);
export const nonPrimitive = workflow(async (_ctx, input: object) => input);
export const functionField = workflow(async (_ctx, input: { f: () => void }) => input);
export const methodField = workflow(async (_ctx, input: WithMethod) => input);
export const notAWorkflow = async (_ctx: unknown, input: { id: string }) => input;
export function plainFunction(): void {}
export const localWorkflow = ((fn: (ctx: unknown, input: { id: string }) => unknown) => fn)(async (_ctx, input) => input);
export const classPrivate = workflow(async (_ctx, input: WithPrivate) => input);
export const classProtected = workflow(async (_ctx, input: WithProtected) => input);
export const classHash = workflow(async (_ctx, input: WithHash) => input);
export const classParamProp = workflow(async (_ctx, input: WithParamProp) => input);
export const voidUnionRequired = workflow(async (_ctx, input: { id: string } | void) => input);
