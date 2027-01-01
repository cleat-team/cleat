# tests/csharp/unbound.d

One `<group>.txt` file per C# SDK group that has deliberately left WIT functions unbound. A line is a WIT
function name; `#` starts a comment. `tests/csharp/unbound_drift_test.go` fails if a function in
`python-sdk/wit/cleat.wit` is neither wired in `packages/cleat-csharp/src` nor listed here, if one is both,
and if a listed name is not in the WIT.

There are no entries as of cleat#4108: the last one, `durable-register-query-handler`, was removed from the
WIT together with the engine handler for it. This README keeps the directory in git (the drift test fails
when the directory is missing) while it is empty. A group that needs an entry adds its own `.txt` file;
only `.txt` files are read.
