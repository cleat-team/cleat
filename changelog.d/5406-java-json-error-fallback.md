---
section: fixed
---
- **The Java SDK's `jsonParse` and `jsonStringify` returned an empty error message on every failure (cleat#5406).** The host refuses either call with an error code and no text, so the wrappers returned `err("")` and a caller logging `getError()` saw nothing. They now return `jsonParse() failed: host returned error code 1. Check that the input is valid JSON and that the input and the result each fit in the 65536-byte buffer.` (`jsonStringify()` for the other wrapper). A message the host does send is still returned unchanged.
