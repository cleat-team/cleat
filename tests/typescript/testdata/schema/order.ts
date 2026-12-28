// A typed, deterministic workflow for the end-to-end start-input test: it returns at once and takes its answer from the input.
// Built as the entry `place_order` and deployed under the name `order`.
import { workflow } from "@cleat/ts";

interface Order {
  id: string;
  tags: string[];
  qty?: number;
}

export const placeOrder = workflow<Order, { id: string; tags: number }>(async (_ctx, input) => ({ id: input.id, tags: input.tags.length }));
