---
section: fixed
---
- **`cleat capability-check` no longer refuses a valid module that imports a table (cleat#4973).** The strict import reader read a table import's
  descriptor as a memory's — limits immediately after the kind byte — but a table's descriptor is `reftype limits`: the element type byte (`0x70`
  funcref, `0x6f` externref) comes first. It therefore took the element type for the limits flags and left the real limits as trailing bytes, so a
  legal module importing a table exited 2 with an "UNMEASURED" verdict instead of being judged. Measured on the 23 bytes `wasm-tools parse` emits
  for `(module (import "env" "tbl" (table 1 funcref)))` (wasm-tools 1.261.0). The same misreading could also accept a malformed descriptor: a table
  carrying a reference type and limits flags but no minimum parsed as valid. A shared (`0x02`/`0x03`) or 64-bit (`0x04`/`0x05`) table limits flag,
  and an element type other than funcref or externref, are now refused by name, where before they were refused as trailing bytes.
