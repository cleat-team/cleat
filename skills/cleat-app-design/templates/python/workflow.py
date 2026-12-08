"""One run per order: a published status, a claim update, a withdraw signal and a deadline.

Design rules: https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md
"""

import json
from dataclasses import dataclass

from cleat_sdk import HostCalls, JsonText, cleat_entry, json_text

DAY_SECONDS = 24 * 60 * 60


@dataclass
class OrderInput:
    # Keep per-call generated fields (a request id, a timestamp) out of the start input:
    # a start with an idempotency key compares the whole input.
    # https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#start-idempotency-what-is-compared
    order_id: str
    review_days: int = 14
    escalate_days: int = 0  # 0 or out of range: escalate at review_days, as the Go template does


@cleat_entry("order")
def order(h: HostCalls, request: OrderInput) -> str:
    """One run per order. The run owns the state machine, the deadline and the human actions."""
    review_days = request.review_days if request.review_days >= 1 else 14
    escalate_days = request.escalate_days
    if escalate_days < 1 or escalate_days > review_days:
        escalate_days = review_days

    state = {"status": "open", "assignee": ""}
    seen: set[str] = set()  # request ids already applied: an update is not idempotent

    def publish() -> None:
        h.set_query_state("order_id", request.order_id)
        h.set_query_state("status", state["status"])
        h.set_query_state("assignee", state["assignee"])

    # An update handler answers the caller, so it checks, then mutates, then returns JSON.
    # Build the result with json_text(value); a plain-text result is refused by the host.
    def claim(payload: str) -> JsonText:
        data = json.loads(payload)
        user, rid = data.get("user", ""), data.get("request_id", "")
        if not user:
            raise ValueError("claim needs a user")
        if rid and rid in seen:
            return json_text(state)
        if state["status"] not in ("open", "escalated"):
            raise ValueError(f"order {request.order_id} is {state['status']}")
        state.update(status="claimed", assignee=user)
        if rid:
            seen.add(rid)
        publish()
        return json_text(state)

    h.register_update_handler("claim", claim)

    publish()  # first thing, so the run can be found by its state from its first segment

    # One wait to the escalation time, then one to the deadline. A signal ends either wait.
    # An update that arrives during a long wait is handled, and the run then goes back to the
    # same wait; the run sees the new status when that wait ends. Do not loop on waits short
    # enough for the worker to hold in memory. See the guide's section on time:
    # https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#4-time
    # A claim during the first wait leaves the status "claimed": the run then ends at the
    # escalation time with that status and does not run the second wait.
    if not h.await_signals(["withdraw"], escalate_days * DAY_SECONDS).timed_out:
        state["status"] = "withdrawn"
    elif state["status"] == "open":
        state["status"] = "escalated"
        publish()
        rest = (review_days - escalate_days) * DAY_SECONDS
        if rest > 0 and not h.await_signals(["withdraw"], rest).timed_out:
            state["status"] = "withdrawn"
    if state["status"] in ("open", "escalated"):
        state["status"] = "expired"
    publish()
    return json.dumps({"order_id": request.order_id, "status": state["status"]})
