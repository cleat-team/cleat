# Starter templates

Two starters, one shape: one run per order, a published `status`, a claim update that takes a
request id and returns JSON, a withdraw signal, and a deadline that escalates. They are the
guide's rules in miniature; read [the guide](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md)
for why each choice is made.

Go, Python and TypeScript are tier 1 ([tiers.yaml](https://github.com/cleat-team/cleat/blob/develop/tiers.yaml)); only Go and Python have a
template here. The other SDKs are tier 2 and have none.

CI compiles neither template. Against the cleat version named in [the skill](../SKILL.md), the Go
template was built with `cleat build -o out .` (it produced a WASM module), and for the Python template
`cleat build` ran the determinism check and reported 0 errors and 0 warnings; its last step,
`componentize-py`, was not installed where it was run, so the Python template was not built to a
module. That last step is UNMEASURED; installing `componentize-py` and running the command below
would measure it. See the guide's last section.

## Go

The files are `go/main.go.tmpl`, `go/go.mod.txt` and `go/cleat.yaml`. The `.tmpl` and `.txt`
suffixes keep them out of this repository's own Go build. Copy the directory, then rename:

```
cp -R go my-order && cd my-order
mv main.go.tmpl main.go && mv go.mod.txt go.mod
go mod tidy
cleat build
```

`cleat.JSONResult` is not in a released SDK yet. Until a release carries it, build against a
cleat checkout by adding two lines to `go.mod` before `go mod tidy`:

```
replace github.com/cleat-team/cleat => <your cleat checkout>
replace github.com/cleat-team/cleat/cleat => <your cleat checkout>/cleat
```

## Python

The files are `python/workflow.py` and `python/requirements.txt`. `json_text` is not in a
released SDK yet, so `python/requirements.txt` installs the SDK from this repository's develop branch;
once a release carries it, pin that version. Python 3.10 or later is needed.

```
cp -R python my-order && cd my-order
pip install -r requirements.txt
cleat build --target python --entry workflow.py:order
```
