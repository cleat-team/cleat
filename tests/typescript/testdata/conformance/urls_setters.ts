// The eight URL setters, compared with Node (cleat#4016). The shim THREW for `href`, `protocol`, `username`, `password`, `host`,
// `hostname`, `port` and `pathname` while Node accepts a valid value and silently IGNORES an invalid one. Both are answers the
// caller goes on to use, so this applies every value of every setter to every receiver in the guest and in Node and compares
// every getter afterwards (`describe`), plus `searchParams` after `href`. A guest that throws where Node ignores prints
// `throws Error` against Node's unchanged URL, so it fails the comparison: the corpus cannot keep a throwing setter.
//
// What is NOT here is what the shim refuses on purpose, because it cannot answer exactly and a value that is plausible and wrong is
// the failure it exists to remove (urls_loud.ts): a host setter given a host whose refusal it cannot be certain of (a non-ASCII
// host that fails to parse, for `é b` here), and an empty host on `foo:/a`, where Node 24 and 26 disagree. Those values are
// skipped for the receivers they would throw on, by `refused` below. A VALID international host (`münchen.de`, `é`, the `xn--` form
// of one) is NOT skipped: it is answered, so it is compared, and a setter that ignored it would print an unchanged URL against Node's.
//
// Plain JavaScript in a .ts name: the SAME source runs in the guest and in Node (typescript_conformance_test.go compares the lines).
declare function __cleat_result(json: string): void;

const describe = (u: any): string => JSON.stringify([u.href, u.origin, u.protocol, u.username, u.password, u.host, u.hostname,
  u.port, u.pathname, u.search, u.hash]);

const receivers: string[] = [
  "http://a/b?c#d", "https://u:p@h:8443/x", "http://a:8/b", "wss://h/", "ws://h/", "ftp://h/", "https://h:443/x",
  // A port that is the DEFAULT of the scheme a `protocol` set will move to: `http://a:443/b` becomes `https://a/b`, and `ws://h:443/`
  // becomes `wss://h/`. A URL written with its own default port (`https://h:443/x`) loses the port when parsed, so it cannot show this.
  "http://a:443/b", "ws://h:443/",
  "file:///C:/a", "file://h/a", "file:///a",
  "foo://u:p@h:9/p?q#f", "foo://h/a", "foo:/a",
  "foo:bar", "mailto:x",
  "http://[::1]:5/",
];
const isSpecial = (u: string): boolean => /^(https?|wss?|ftp|file):/.test(u);

const values: Record<string, string[]> = {
  href: ["x", "", "http://z/", "https://u:p@z:8080/p?q=1&r=2#f", "foo:bar", "foo://h/a b", "//z", "http://a b/", "  http://z/  ", "http://z/\t?\nq", "file:///C:/x", "mailto:a@b", "http://a:99999/"],
  protocol: ["https", "https:", "https://x", "http", "ftp:", "ws:", "wss", "file", "FILE", "foo", "x", "ws", "", ":", "1x", "a b", "https\t", "ht\ttps", "baz", "foo:", "javascript:"],
  username: ["a", "a b", "é", "", "a:b", "a@b", "a/b", "a?b", "a#b", "a\tb", "a\nb", "a\rb", "\tx", "%41", "a%zz"],
  password: ["a", "a b", "é", "", "a:b", "a@b", "a/b", "a?b", "a#b", "a\tb", "a\nb", "a\rb", "\tx", "%41"],
  host: [
    "z", "z:9", "z:99999", "z:9x", "z:", "Z.COM", "x:y", "b:80", "b:443", "a:8", "[::1]", "[::1]:99999", "[::1]:9x", "[::2]:99999", "[::1]x", "[::1", "[::]:7", "[1:2:3:4:5:6:7:8]:5",
    "a b", "a/b", "a?b", "a#b", "a@b", "a\\b", "a<b", "a|b", "a^b", "1.2.3.4.5", "0x7f.1", "1.2.3.4", "127.1", "256.1.1.1", "%FF.com", "a%C3", "%41%42", "a%zz", "\tz", "z\n", "z\t:\t9",
    "", "x", "x:5", ":5", ":", "/x", "?x", "#x", "z/q?r#s", "z/", "localhost", "LOCALHOST", "z:9/q", "z:0", "z:00080", "xn--mnchen-3ya.de", "münchen.de", "é", "é b",
  ],
  hostname: [
    "z", "z:9", "a:9", "b:80", "[::1]", "[::1]:9", "[::1]x", "[::1", "a b", "a/b", "z/q", "z?q", "z#q", "1.2.3.4.5", "0x7f.1", "%FF.com", "a%C3", "\tz", "",
    "x", ":", ":5", "é", "é b", "münchen.de", "localhost", "Z.COM",
  ],
  port: ["", "5", "0", "65535", "65536", "99999999999", "9x", "9 ", " 9", "x", "-1", "80", "443", "8443", "0080", "\t9", "9\t", "\t", "\n", "\r", " ", "\t\n", "9/x", "9?x", "1e3", "٣", "8,9"],
  pathname: ["x", "/x", "", "/", "/a/../b", "a/./b", "../q", "%2e%2e", "%2e", "\\x", "/a\\b", "é", "a b", "?q", "#h", "a?b#c", "a\tb", "//x", "///x", "/./x", "C|/x", "/D:/b", "/D|/b", "/C:", "C:", "/%41", "/a%zz", "a/b/", "a//b"],
};

// A value the guest REFUSES on purpose (urls_loud.ts), left out for the receivers it would throw on. The list is EXPLICIT, and
// short on purpose: the IDNA path of a host setter (`münchen.de`, `é`, `xn--mnchen-3ya.de`) is compared like any other value, and
// only a host the shim cannot parse AND cannot be certain Node refuses throws. In this corpus that is one value, `é b`: non-ASCII, so
// the shim cannot tell whether Node's table maps it, and with a space, which Node refuses on both versions. The corpus is run on both
// Node 24.21.0 and 26.4.0 and every other host value in it, `é`, `münchen.de` and the `xn--` one included, is answered alike.
const refused = (receiver: string, setter: string, value: string): boolean => {
  if (setter !== "host" && setter !== "hostname") return false;
  if (isSpecial(receiver) && value === "é b") return true;
  // An empty host (no characters before a "/", "?", "#" or the end) on a non-special URL with NO host: Node 24 and 26 disagree.
  if (receiver === "foo:/a" && /^(|[\/?#].*)$/.test(value)) return true;
  return false;
};

const show = (f: () => unknown): string => {
  try { return String(f()); } catch (e) { return "throws " + (e as Error).name; }
};

export function urlsSetters(): void {
  const out: string[] = [];
  // The accessor shapes: Node defines each as an enumerable accessor with a getter and a setter (`origin` and `searchParams`
  // have no setter).
  for (const n of ["href", "origin", "protocol", "username", "password", "host", "hostname", "port", "pathname", "search", "searchParams", "hash"]) {
    const d = Object.getOwnPropertyDescriptor(URL.prototype, n)!;
    out.push(`shape ${n}: enumerable=${d.enumerable} configurable=${d.configurable} get=${typeof d.get} set=${typeof d.set}`);
  }
  for (const setter of Object.keys(values)) {
    for (const receiver of receivers) {
      for (const value of values[setter]) {
        if (refused(receiver, setter, value)) continue;
        out.push(`${receiver} ${setter}=${JSON.stringify(value)} -> ${show(() => {
          const u: any = new URL(receiver);
          const before = u.searchParams;
          u[setter] = value;
          // `href` and `search` re-read the query, so the linked searchParams must follow, and it must be the same object.
          const sp = setter === "href" ? ` | sp=${u.searchParams.toString()} size=${u.searchParams.size} same=${u.searchParams === before}` : "";
          return describe(u) + sp;
        })}`);
      }
    }
  }
  // A URL's searchParams follow `href`, and `href` replaces the record the searchParams were built from.
  const u = new URL("http://a/p?x=1");
  const sp = u.searchParams;
  u.href = "http://b/q?y=2&z=3";
  out.push(`searchParams after href -> ${sp.toString()} | ${u.searchParams === sp} | ${describe(u)}`);
  sp.append("k", "v");
  out.push(`append after href -> ${u.href}`);
  __cleat_result(JSON.stringify(out));
}
