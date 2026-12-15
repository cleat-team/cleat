import { runCases, emit, type Case } from "../conformance/sweep/lib";
import { z } from "zod";
const issues = (r: any) => (r.success ? "ok:" + JSON.stringify(r.data) : r.error.issues.map((i: any) => i.code + "@" + i.path.join(".")));
const cases: Case[] = [
  { name: "object with nested array", run: () => issues(z.object({ a: z.array(z.object({ b: z.number() })) }).safeParse({ a: [{ b: 1 }, { b: "x" }] })) },
  { name: "safeParse failure codes", run: () => issues(z.object({ n: z.string().min(3), m: z.number().int() }).safeParse({ n: "ab", m: 1.5 })) },
  { name: "email valid", run: () => issues(z.string().email().safeParse("a@b.co")) },
  { name: "email invalid", run: () => issues(z.string().email().safeParse("a@@b")) },
  { name: "uuid valid", run: () => issues(z.string().uuid().safeParse("123e4567-e89b-42d3-a456-426614174000")) },
  { name: "uuid invalid", run: () => issues(z.string().uuid().safeParse("nope")) },
  { name: "url valid", run: () => issues(z.string().url().safeParse("https://example.com/a?b=1")) },
  { name: "url invalid", run: () => issues(z.string().url().safeParse("not a url")) },
  { name: "iso datetime", run: () => [issues(z.string().datetime().safeParse("2024-01-02T03:04:05Z")), issues(z.string().datetime().safeParse("2024-13-02T03:04:05Z"))] },
  { name: "coerce.date", run: () => { const r: any = z.coerce.date().safeParse("2024-01-02"); return r.success ? r.data.getTime() : issues(r); } },
  { name: "coerce.date invalid", run: () => issues(z.coerce.date().safeParse("nope")) },
  { name: "transform", run: () => issues(z.string().transform(s => s.length).safeParse("abcd")) },
  { name: "coerce.number", run: () => [issues(z.coerce.number().safeParse(" 12 ")), issues(z.coerce.number().safeParse("0x10")), issues(z.coerce.number().safeParse(""))] },
  { name: "regex and uuid-less ids", run: () => issues(z.string().regex(/^\p{L}+$/u).safeParse("héllo")), dep: "ucd" },
  { name: "enum and union", run: () => issues(z.union([z.enum(["a", "b"]), z.number()]).safeParse("c")) },
];
export function sweepNpm(): void { emit(runCases("zod", cases)); }
