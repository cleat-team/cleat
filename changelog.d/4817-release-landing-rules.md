---
section: changed
---
- **The release process page now states the release-branch landing rules (cleat#4817).** The page records that a release branch is created at a commit that has landed, that the cut reaches it through a merge-commit pull request, that the full 40-character `rc-` tag is the one to pin, and how the changelog guard reads a release pull request against its base. Evidence: the 0.7.0 cut of 2026-12-07 (#4811, #4814, #4815).
