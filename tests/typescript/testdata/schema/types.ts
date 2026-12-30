// Types imported by typed.ts, to prove the emitter follows a local import and a re-export.
export interface Line {
  sku: string;
  qty?: number | undefined;
}

export interface Address {
  city: string;
  zip: string | null;
}
