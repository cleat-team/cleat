# Contract: cleat-4812-develop-image-diagnosis: cleat#4812/#4689: the two image failures, read-only

The base is current `develop` (read only). This task makes no branch and no PR.

## Files

- **No file is modified.** You read two workflow runs' logs via `gh run view`, and registry tags via `docker buildx imagetools inspect` (read only).
- **Every claim carries READ or UNMEASURED.**

## Safety

- Read-only: no `git` writes, no containers you start (a `docker buildx imagetools inspect` is a registry read), no SSH.
- Never read, print or copy any credential.
- Never touch the dogfood box or any `ws-cleat-*` container.

## Other

- **The result is the deliverable**: per issue, the quoted root-cause line, the recovery verdict, and whether a change is owed and who can push it.
- **Not done** is a section, not a failure.
