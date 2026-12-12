"""NOT imported by workflow.py, so its plugin call must not be recorded: a false NAME is a hard dependency."""


def other(h):
    h.plugin_call("other", "x", {})
