#!/usr/bin/env python3
"""A PR's latest ROUTED comment names the PR's current, full, 40-character head sha.

Three routing-hygiene misses in one night (2026-10-09/10) made this checkable rather than
conventional: a stale ROUTED comment left after a push (the convention this file's own author's
PR #3286 hit), a PR routed by direct message with no comment posted at all (#3293, caught by a
peer reading the thread), and a ROUTED comment whose cited sha was mistyped past its first 8
characters and resolves to no commit at all (#3293 again, caught by a peer who checked).

The third is why this compares FULL shas, never prefixes, and why that is the one hard
constraint: #3293's fabricated sha shared its first EIGHT characters with the real head
(`9fa45118...`) and then diverged. A prefix check -- `cited.startswith(prefix_of(head))` or the
reverse -- would have read that stale comment as valid. See CLAUDE.md's whole "Is this result
real?" section and `a-sha-is-quoted-at-many-lengths-so-match-a-prefix.md`: the remedy there is
the same one this script exists to make mechanical -- always the full 40, never a prefix.

What this does NOT check (said out loud, per this repo's own convention for a guard's limits):
it has no opinion about the FIRST miss (no comment posted at all) beyond `--require-routed`,
which only asserts one exists somewhere in the PR's history, not that it was posted promptly, or
that a cross-session message was also sent. Convention still carries that half.

It reads only a comment's FIRST line, so a ROUTED line further down is not a routing comment and
a sentence that mentions ROUTED mid-body does not count. "No ROUTED comment yet" and "a ROUTED line
in a form this guard cannot read" are different states, though: cleat#4030 routed with
`ROUTED ... <sha>` at the END of a summary body, the guard found no ROUTED comment, and Lint went
green over a check that measured nothing. So when NO comment has a ROUTED first line, a comment
with a later line that starts with `ROUTED` (no leading whitespace) AND carries a full 40-hex sha
on that same line is reported (exit 1), naming the comment and line. A ROUTED line further down
with no full sha, a quoted "ROUTED" mid-sentence, and an indented one are not reported: they read
as prose. With `--require-routed` the exit status and message are unchanged (2, no first-line
ROUTED); a misplaced line is not reported on that path.

Exit status, and why there are three:

  0  the PR's latest ROUTED comment (if any, or if found when --require-routed is not passed)
     names the current head, verbatim, as a full 40-character sha
  1  a finding: a ROUTED comment exists and names something else -- a different sha, an
     abbreviated one, or text that is not sha-shaped at all; or no comment has a ROUTED first
     line but one has a later line starting with ROUTED that carries a full sha (cleat#4034)
  2  this check could not establish what it measures: the PR could not be read (`gh` failed, no
     network, a bad PR number), or --require-routed was passed and no ROUTED comment exists at
     all. A scan that finds nothing agrees with every tree, correct or not -- see CLAUDE.md,
     "Is this result real?".

The comparison logic (`verdict`) takes plain data -- a list of comment bodies in creation order,
and the head sha -- so --self-test exercises it directly, with no `gh` call and no network.
"""
import json
import re
import subprocess
import sys

FULL_SHA = re.compile(r"\b([0-9a-f]{40})\b")
# A line that starts with ROUTED, no leading whitespace -- the same anchoring as the first-line
# `startswith` in latest_routed. Used with .match, on lines after a comment's first.
MISPLACED_ROUTED = re.compile(r"ROUTED\b")
# Any run of 7+ hex characters that is NOT part of a longer run -- used only to distinguish
# "cited something sha-shaped but short" from "cited no sha at all" for the finding message.
SHA_SHAPED = re.compile(r"\b([0-9a-f]{7,39})\b")


class Unmeasured(Exception):
    pass


def latest_routed(bodies):
    """The last comment (by position -- callers pass them in creation order) whose body's
    FIRST LINE starts with "ROUTED", per this repo's convention that a verdict is detected by
    its leading line only, never by a substring search of the whole body. Returns None if none
    does."""
    found = None
    for body in bodies:
        first_line = body.split("\n", 1)[0]
        if first_line.startswith("ROUTED"):
            found = body
    return found


def misplaced_routed(bodies, labels=None):
    """The first ROUTED line this guard cannot read: a line AFTER a comment's first that starts
    with "ROUTED" and carries a full 40-hex sha on the same line. Returns (label, line_no) with a
    1-based line number, in comment order then line order, or None. `labels` parallels `bodies`
    (the comment's URL); without it a comment is labelled "#<1-based position>"."""
    for i, body in enumerate(bodies):
        for n, line in enumerate(body.split("\n")[1:], start=2):
            if MISPLACED_ROUTED.match(line) and FULL_SHA.search(line.lower()):
                return (labels[i] if labels else f"#{i + 1}"), n
    return None


def verdict(bodies, head_sha, require_routed, labels=None):
    """Returns (code, message). Pure: no I/O, so --self-test exercises this directly."""
    head_sha = head_sha.strip().lower()
    if not FULL_SHA.fullmatch(head_sha):
        raise Unmeasured(f"the supplied head sha {head_sha!r} is not a full 40-character hex string")

    comment = latest_routed(bodies)
    if comment is None:
        if require_routed:
            raise Unmeasured("no comment whose first line starts with \"ROUTED\" was found on this PR")
        hit = misplaced_routed(bodies, labels)
        if hit:
            label, line_no = hit
            return 1, (f"a ROUTED line was found on line {line_no} of comment {label}; the convention is "
                       "the FIRST line, so this guard cannot read it -- re-post it with ROUTED as the first line")
        return 0, "OK: no ROUTED comment on this PR (nothing to check; pass --require-routed to demand one)"

    full_matches = FULL_SHA.findall(comment.lower())
    if not full_matches:
        shaped = SHA_SHAPED.findall(comment.lower())
        if shaped:
            return 1, (f"the latest ROUTED comment cites {shaped[0]!r} ({len(shaped[0])} hex characters), "
                        "not a full 40-character sha -- an abbreviated or truncated sha reads as valid under "
                        "a prefix check and is exactly the shape of mistake this script exists to catch")
        return 1, "the latest ROUTED comment names no sha-shaped text at all"

    if len(full_matches) > 1 and len(set(full_matches)) > 1:
        return 1, (f"the latest ROUTED comment cites {len(set(full_matches))} different full shas "
                    f"({', '.join(sorted(set(full_matches)))}) -- ambiguous, needs a human to disambiguate")

    cited = full_matches[0]
    if cited != head_sha:
        return 1, (f"the latest ROUTED comment cites {cited}, but the PR's current head is {head_sha} -- "
                    "stale (pushed since) or mistyped; compared as full strings, never as a prefix")

    return 0, f"OK: the latest ROUTED comment names the current head {head_sha}"


def gh_pr_comments(repo, pr):
    try:
        out = subprocess.run(
            ["gh", "pr", "view", str(pr), "--repo", repo, "--json", "comments,headRefOid"],
            capture_output=True, check=True, text=True,
        ).stdout
    except FileNotFoundError:
        raise Unmeasured("gh is not installed")
    except subprocess.CalledProcessError as e:
        raise Unmeasured(f"gh pr view {pr} --repo {repo} failed: {e.stderr.strip()}")
    try:
        data = json.loads(out)
    except json.JSONDecodeError as e:
        raise Unmeasured(f"gh pr view returned unparseable JSON: {e}")
    comments = data.get("comments", [])
    bodies = [c["body"] for c in comments]
    labels = [c.get("url") or c.get("id") or f"#{i + 1}" for i, c in enumerate(comments)]
    head = data.get("headRefOid", "")
    if not head:
        raise Unmeasured(f"gh pr view {pr} returned no headRefOid")
    return bodies, labels, head


def main(repo, pr, require_routed):
    bodies, labels, head = gh_pr_comments(repo, pr)
    code, message = verdict(bodies, head, require_routed, labels)
    print(message)
    return code


def self_test():
    failures = []

    def expect(name, bodies, head, require_routed, want_rc, want_in_message, labels=None):
        try:
            rc, msg = verdict(bodies, head, require_routed, labels)
        except Unmeasured as e:
            rc, msg = 2, f"UNMEASURED: {e}"
        ok = rc == want_rc and want_in_message in msg
        print(f"  {'ok  ' if ok else 'FAIL'} {name}: rc={rc} (want {want_rc}), msg has {want_in_message!r}: {want_in_message in msg}")
        if not ok:
            failures.append(name)
            print(f"    full message: {msg}")

    real_head = "9fa45118370d0d916672e2588b9836fc90eb5892"
    stale_head = "9fa45118370d0d916672e2588b9836fc90eb5893"  # last hex digit differs
    fabricated = "9fa451189e0edd7c1f2a98c07bb9fcd9be6d7bdc"  # #3293's real incident: shares only the first 8 chars

    print("check-pr-routed-sha --self-test")

    expect("no ROUTED comment, not required: pass",
           ["NOT A VERDICT -- holding for CI", "just a regular comment"], real_head, False,
           0, "no ROUTED comment")

    expect("no ROUTED comment, required: UNMEASURED",
           ["NOT A VERDICT -- holding for CI"], real_head, True,
           2, "no comment whose first line")

    expect("ROUTED comment names the current head exactly: pass",
           [f"ROUTED — sent to cleat-review for a verdict on {real_head}. Scope: ..."], real_head, False,
           0, "OK: the latest ROUTED comment names the current head")

    expect("ROUTED comment is stale (names the previous head): finding",
           [f"ROUTED — sent to cleat-review for a verdict on {stale_head}."], real_head, False,
           1, "stale (pushed since) or mistyped")

    expect("the #3293 incident: a sha sharing only its first 8 characters with the real head",
           [f"ROUTED — sent to cleat-review for a verdict on {fabricated}."], real_head, False,
           1, f"but the PR's current head is {real_head}")

    expect("a prefix would wrongly pass this if it were used -- confirm it is NOT used",
           [f"ROUTED — sent to cleat-review for a verdict on {real_head[:8]}."], real_head, False,
           1, "not a full 40-character sha")

    expect("only the LATEST comment counts, even when an earlier ROUTED named something else",
           [f"ROUTED — sent to cleat-review for a verdict on {stale_head}.",
            "NOT A VERDICT -- cleat-review holding for CI",
            f"ROUTED — sent to cleat-review for a verdict on {real_head}. Corrected head."],
           real_head, False,
           0, "OK: the latest ROUTED comment names the current head")

    expect("ROUTED on a later line, with a full sha, and no first-line ROUTED: now reported -- cleat#4034",
           [f"Something else first.\nROUTED — sent to cleat-review for a verdict on {real_head}."],
           real_head, False,
           1, "found on line 2 of comment #1")

    expect("a NOT A VERDICT comment that happens to quote a full sha is not itself a ROUTED comment",
           [f"NOT A VERDICT — cleat-review on #3293 at {real_head}, still checking."],
           real_head, False,
           0, "no ROUTED comment")

    expect("two different full shas cited in one ROUTED comment: ambiguous finding",
           [f"ROUTED — verdict on {real_head}, superseding {stale_head}."], real_head, False,
           1, "different full shas")

    expect("no sha-shaped text at all in the ROUTED comment: finding",
           ["ROUTED — sent to cleat-review for a verdict on the latest push."], real_head, False,
           1, "no sha-shaped text at all")

    # cleat#4034: the #4030 shape -- ROUTED + a full sha on the LAST line of a summary body.
    summary_4030 = ("Group D is ready for review.\n\nDetails of the change.\n"
                    f"ROUTED — sent to cleat-review for a verdict on {real_head}")
    expect("the #4030 shape: ROUTED + full sha on the last line: finding naming the line and comment",
           [summary_4030], real_head, False,
           1, "found on line 4 of comment #1")
    expect("the #4030 shape: the message says how to fix it",
           [summary_4030], real_head, False,
           1, "re-post it with ROUTED as the first line")
    expect("a FINAL body quoting ROUTED mid-sentence is not a ROUTED line",
           [f"FINAL — approved.\nThe ROUTED comment named {real_head} earlier."], real_head, False,
           0, "no ROUTED comment")
    expect("not yet routed (no comment mentions ROUTED at all): pass",
           ["just a comment", "NOT A VERDICT -- holding"], real_head, False,
           0, "no ROUTED comment")
    expect("a later ROUTED line with NO sha reads as prose: pass",
           ["Summary.\nROUTED — sent for a verdict on the latest push."], real_head, False,
           0, "no ROUTED comment")
    expect("a later ROUTED line with a SHORT sha reads as prose: pass",
           [f"Summary.\nROUTED — verdict on {real_head[:8]}."], real_head, False,
           0, "no ROUTED comment")
    expect("the misplaced line is in the 2nd comment: labelled by position",
           ["chatter", f"Summary\nROUTED — on {real_head}"], real_head, False,
           1, "of comment #2")
    expect("a first-line ROUTED exists: a misplaced line elsewhere is ignored, normal path decides",
           [f"Summary\nROUTED — on {stale_head}", f"ROUTED — on {real_head}"], real_head, False,
           0, "OK: the latest ROUTED comment names the current head")
    expect("an indented ROUTED line is not at line start: pass",
           [f"x\n  ROUTED — on {real_head}"], real_head, False,
           0, "no ROUTED comment")
    expect("--require-routed with a misplaced line: status and message unchanged (UNMEASURED)",
           [summary_4030], real_head, True,
           2, "no comment whose first line")
    expect("labels passed in are used in the message",
           [summary_4030], real_head, False,
           1, "#issuecomment-9", labels=["https://example.invalid/pull/1#issuecomment-9"])

    try:
        verdict(["ROUTED — x"], "not-a-sha", False)
        ok = False
    except Unmeasured as e:
        ok = "not a full 40-character hex string" in str(e)
    print(f"  {'ok  ' if ok else 'FAIL'} a non-sha-shaped head sha argument is UNMEASURED, not a verdict")
    if not ok:
        failures.append("non-sha head argument")

    if failures:
        print(f"SELF-TEST FAILED: {failures}")
        return 1
    print("self-test passed")
    return 0


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "--self-test":
        sys.exit(self_test())
    args = sys.argv[1:]
    require_routed = "--require-routed" in args
    args = [a for a in args if a != "--require-routed"]
    if len(args) != 2:
        print("usage: check-pr-routed-sha.py <owner/repo> <pr-number> [--require-routed]", file=sys.stderr)
        print("       check-pr-routed-sha.py --self-test", file=sys.stderr)
        sys.exit(2)
    try:
        sys.exit(main(args[0], args[1], require_routed))
    except Unmeasured as e:
        print(f"UNMEASURED: {e}", file=sys.stderr)
        sys.exit(2)
