"""A local module the entry imports: its plugin call counts."""


def notify(h, user_id):
    h.plugin_call("notifications", "send_webhook", {"user": user_id})
    return {"ok": True}
