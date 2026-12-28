// The same entry as order.ts with an input the emitter cannot type, so a build of it writes no schema sidecar.
import { workflow } from "@cleat/ts";

export const placeOrder = workflow(async (_ctx, input: unknown) => ({ seen: input !== undefined }));
