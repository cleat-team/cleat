// A space before "?" or "#" in an opaque path (cleat#4021), compared with Node. The path of `foo:a #x` is `a%20`, not `a `: the
// parser percent-encodes a trailing space when a query or fragment follows it. Node does this at PARSE time, so clearing the hash
// afterwards leaves `foo:a%20` and not `foo:a`. The shim kept the raw space, and dropped it when the fragment was cleared.
//
// Plain JavaScript in a .ts name: the SAME source runs in the guest and in Node (typescript_conformance_test.go compares the lines).
declare function __cleat_result(json: string): void;

const show = (f: () => unknown): string => {
  try { return String(f()); } catch (e) { return "throws " + (e as Error).name; }
};

const describe = (u: any): string => JSON.stringify([u.href, u.origin, u.protocol, u.username, u.password, u.host, u.hostname,
  u.port, u.pathname, u.search, u.hash]);

const receivers: string[] = [
  "foo:a #x", "foo:a ?x", "foo:a  #x", "foo: #x", "foo:a ?x#y", "foo:a\t #x", "mailto:a b #x", "foo:a b", "foo:a ", "foo:a  ", "foo: ",
  "foo:a %20#x", "foo:a # x", "foo:a b #x", "foo:/a #x", "foo://h/a #x", "data:text/plain,a #x",
];

export function urlsOpaque(): void {
  const out: string[] = [];
  for (const s of receivers) {
    out.push(`new URL(${JSON.stringify(s)}) -> ${show(() => describe(new URL(s)))}`);
    // Each mutation on a fresh URL, so a lost or kept space shows in the href.
    out.push(`  hash = '' -> ${show(() => { const u = new URL(s); u.hash = ""; return describe(u); })}`);
    out.push(`  search = '' -> ${show(() => { const u = new URL(s); u.search = ""; return describe(u); })}`);
    out.push(`  search = q -> ${show(() => { const u = new URL(s); u.search = "q"; return describe(u); })}`);
    out.push(`  hash = h -> ${show(() => { const u = new URL(s); u.hash = "h"; return describe(u); })}`);
    out.push(`  searchParams.append -> ${show(() => { const u = new URL(s); u.searchParams.append("k", "v"); return describe(u); })}`);
    out.push(`  searchParams.delete -> ${show(() => { const u = new URL(s); u.searchParams.delete("k"); return describe(u); })}`);
  }
  // A relative reference against an opaque base keeps the base's path and replaces its fragment.
  out.push(`new URL("#y", "foo:a #x") -> ${show(() => describe(new URL("#y", "foo:a #x")))}`);
  out.push(`new URL("", "foo:a #x") -> ${show(() => describe(new URL("", "foo:a #x")))}`);
  out.push(`new URL("?q", "foo:a #x") -> ${show(() => describe(new URL("?q", "foo:a #x")))}`);
  __cleat_result(JSON.stringify(out));
}
