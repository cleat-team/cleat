---
section: fixed
---
- **The C# `HostCalls.RunDetached` remarks stated the opposite of what the engine does (cleat#5225).** They said a start the child-workflow store refused is not
  reported and that the host answers success with a made-up run id. That stopped being true with cleat#4114: a refused start is reported as a
  `CleatCallException` with `Code` 0 and the message `run-detached failed: host status code 3`, and a replay refuses it again. The remarks now say so, and
  name the one case that still starts nothing and reports nothing (an embedding with no child-workflow store). A comment only: no behaviour changed.
