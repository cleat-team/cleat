---
section: changed
---
- **`cleat deploy` to PostgreSQL says when a redeploy replaced the existing definition's bytes (cleat#3792).** A redeploy of different bytes under the same name and
  version, allowed because no run is open on it or because `--force` was passed, printed the same `Deployed workflow "x" version 1` line as a first deploy. It now
  prints one more line after it, `  Replaced the existing definition: version 1 held different bytes.` A first deploy, a redeploy of identical bytes and a no-op
  print what they printed before. MySQL, SQL Server and `--worker-url` deploys print no such line: their path does not report which of the three it was.
