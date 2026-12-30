// A timer is not part of the runtime the workflow runs in (TS001).
export async function wait(): Promise<void> {
  await new Promise<void>((resolve) => setTimeout(resolve, 1000));
}
