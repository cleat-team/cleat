"""Update handler workflow - registers a handler and stays alive to receive updates.

An external client sends an update to the running workflow::

    POST /api/workflows/{run_id}/update/approve   {"approved": true, "reason": "ok"}
    -> 202 {"promise_id": "..."}

It reads the handler's return value from ``GET /api/workflows/{run_id}/promises``
(the promise with that id: ``status``, ``result`` or ``error_msg``). See
docs/how-to/call-an-update.md.
"""

import json
from dataclasses import dataclass

from cleat_sdk import HostCalls, JsonText, cleat_entry, json_text

WAIT_SECONDS = 30
MAX_WAITS = 120  # one hour


@dataclass
class ApprovalRequest:
    task_id: str
    requires_approval: bool = True


@cleat_entry("approval_workflow")
def approval_workflow(h: HostCalls, request: ApprovalRequest) -> str:
    """Wait for an "approve" update, then finish."""
    h.log(f"Starting approval workflow for task {request.task_id}")
    decision: dict = {}

    def handle_approve(payload: str) -> JsonText:
        """Record the decision. Raising rejects the caller's promise with the text."""
        data = json.loads(payload)
        if not data.get("approved") and not data.get("reason"):
            raise ValueError("reason is required when approved is false")
        decision.update(approved=bool(data.get("approved")), reason=data.get("reason", ""))
        h.log(f"Approval decision for {request.task_id}: {decision['approved']}")
        return json_text({"task_id": request.task_id, **decision})

    def validate_approve(payload: str) -> bool:
        """A cheap shape check; it can only say yes or no."""
        try:
            data = json.loads(payload)
        except (json.JSONDecodeError, TypeError):
            return False
        return isinstance(data, dict) and "approved" in data

    h.register_update_handler("approve", handler=handle_approve, validator=validate_approve)

    # Each await_signals is a dispatch point: an update is handled there, then the run
    # goes back to the same wait. A short slice also bounds the delay on 0.6.0.
    for _ in range(MAX_WAITS):
        if decision:
            break
        if not h.await_signals(["cancel"], WAIT_SECONDS).timed_out:
            return json.dumps({"status": "cancelled", "task_id": request.task_id})
    if not decision:
        return json.dumps({"status": "timed_out", "task_id": request.task_id})
    status = "approved" if decision["approved"] else "rejected"
    return json.dumps({"status": status, "task_id": request.task_id, **decision})
