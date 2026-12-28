// Ambient network I/O is not recorded (TS005).
export async function load(): Promise<string> {
  const res = await fetch("https://example.com/");
  return res.text();
}
