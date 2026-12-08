import { h } from "./helper";
import "@cleat/ts";
import { o } from "../outside/out";
import type { T } from "./typesonly";
import "./esm.js";
// see "./commented" and the import below
/* import "./c2" */
const m = require("./req");
import r2 = require("./req2");
const p = "./nope";
export async function run(ctx: any) {
  await import("./lazy");
  await ctx.pluginCall("workflow-plugin", "x", {});
}
