---
section: added
---
- **`cleat build --target csharp` writes `<wasm>.schema.json`, so a C# workflow's start input is validated before a run exists (cleat#5320).** Each entry
  point's params schema is the strongest the build can prove from its input type and the context's System.Text.Json options (primitives, DTO members,
  lists, nullable and required members) and `{}` for anything it cannot read exactly, so no schema refuses an input the decoder accepts. A C# workflow
  rebuilt and redeployed is checked at start; one that is not stays untyped. Opt out per deploy with `cleatctl deploy workflow --no-validate-input`.
