// What the URL shim REFUSES (cleat#3829, cleat#3898). Each of these is an operation the guest cannot answer exactly, and the
// requirement is that it THROWS the shim's own error and never returns a value: a plausible wrong answer is the failure the shim
// exists to remove. Only the guest runs this; Node accepts or silently ignores every one of them, which is the point. Every line
// must read "loud", and the label after it says which case it was.
//
// This file used to hold all eight URL setters (cleat#4016). Six of them are now compared with Node (urls_setters.ts), and so are
// `host` and `hostname` for every value the shim can answer. What remains here is the part of those two it cannot. The other half of
// the rule, that a CERTAIN refusal is ignored and does not throw, is held by the compared corpus, not here: `host = "a b"` and
// `host = "1.2.3.4.5"` are lines on which Node prints an unchanged URL, so a guest that threw would print `throws Error` and fail
// `compareLines`.
declare function __cleat_result(json: string): void;

const loud = (label: string, f: () => unknown): string => {
  try {
    return `${label}: WRONG, returned ${String(f())}`;
  } catch (e) {
    const m = (e as Error).message;
    return m.indexOf("cleat: URL:") === 0 && m.indexOf("is not supported in the guest") > 0 ? "loud: " + label : `${label}: threw the wrong error: ${m}`;
  }
};

export function urlsLoud(): void {
  const out: string[] = [];
  const set = (label: string, url: string, name: string, value: string) =>
    out.push(loud(`set ${name} = ${JSON.stringify(value)} on ${url} (${label})`, () => { const u: any = new URL(url); u[name] = value; return u.href; }));
  // The `host` and `hostname` setters. The constructor and `href` throw a TypeError whenever the shim cannot parse a host, which is
  // loud either way. A setter that ignored such a value would be SILENT where Node sets it, so the shim ignores a host only when
  // the refusal is certain on every Node version (ASCII, no `xn--` label, or invalid UTF-8 after percent-decoding) and throws for
  // any other. These are the others, each a host Node answers:
  set("Cherokee: Node folds it to uppercase, the shim has no UTS46 table", "http://a/b", "host", "\u13e3\u13b3\u13a9.com");
  set("Cherokee", "http://a/b", "hostname", "\u13e3\u13b3\u13a9.com");
  set("Arabic-Indic digits, bidi class AN, which Node 24 and 26 disagree about", "http://a/b", "hostname", "\u0661\u0662\u0663.com");
  set("malformed xn-- label, which Node 24 and 26 disagree about", "http://a/b", "hostname", "xn--a.com");
  set("xn-- label that decodes to a lone ZWNJ", "http://a/b", "host", "xn--1ug.com");
  set("Latin ZWNJ", "http://a/b", "host", "a\u200cb.com");
  set("non-ASCII with a space: Node refuses it on both versions, but the shim's test for a CERTAIN refusal is \"pure ASCII\", which the \u00e9 defeats, so it throws (loud and safe, though not exact)", "http://a/b", "host", "\u00e9 b");
  set("non-ASCII on another special scheme", "ftp://h/", "hostname", "\u00e9 b");
  // An empty host on a non-special URL that has none: Node 26 leaves `foo:/a` and Node 24 gives `foo:///a`.
  set("Node 24 and 26 disagree", "foo:/a", "host", "");
  set("Node 24 and 26 disagree", "foo:/a", "hostname", "");
  set("Node 24 and 26 disagree", "foo:/a", "host", "/x");
  __cleat_result(JSON.stringify(out));
}
