"""CleatClient's own logic, against a local stand-in for the worker (cleat#4544).

THIS FILE IS NOT THE EVIDENCE THAT THE ROUTES ARE RIGHT. A stand-in answers whatever it is written to answer, which is the failure that left the client broken
against the real worker. What proves the routes and bodies is
``cmd/cleat-worker/a_python_client_works_against_a_real_worker_test.go``, which boots the real binary. What is tested here is what a worker cannot be made to do on
demand: a handler that refuses, an update that is never answered, a 409 that clears, and how a payload becomes text.
"""

from __future__ import annotations

import json
import threading
import urllib.parse
from http.server import BaseHTTPRequestHandler, HTTPServer

import pytest

from cleat_sdk.client import CleatAPIError, CleatClient, UpdateRejected


class _Worker:
    """Records requests; answers from a script of (status, body[, headers]) per (method, path)."""

    def __init__(self) -> None:
        self.requests: list[tuple[str, str, dict, str]] = []
        self.script: dict[tuple[str, str], list[tuple]] = {}
        self.url = ""

    def on(self, method: str, path: str, *answers: tuple) -> None:
        self.script[(method, path)] = list(answers)

    def handler(self):
        worker = self

        class H(BaseHTTPRequestHandler):
            def _answer(self) -> None:
                n = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(n).decode() if n else ""
                worker.requests.append((self.command, self.path, dict(self.headers), body))
                answers = worker.script.get((self.command, self.path.split("?")[0]))
                if not answers:
                    answer: tuple = (404, {"error": "not found"})
                else:
                    # the last answer repeats, so a script of one answers every request the same way
                    answer = answers[0] if len(answers) == 1 else answers.pop(0)
                status, payload = answer[0], answer[1]
                extra = answer[2] if len(answer) > 2 else {}
                raw = json.dumps(payload).encode()
                self.send_response(status)
                for name, value in extra.items():
                    self.send_header(name, value)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            do_GET = do_POST = _answer

            def log_message(self, *args) -> None:  # silence
                pass

        return H


@pytest.fixture
def worker():
    w = _Worker()
    srv = HTTPServer(("127.0.0.1", 0), w.handler())
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    w.url = f"http://127.0.0.1:{srv.server_address[1]}"
    yield w
    srv.shutdown()


def _promises(*rows: dict) -> tuple[int, object]:
    return 200, list(rows)


def test_a_client_with_a_key_sends_it_and_one_without_sends_nothing(worker, monkeypatch):
    monkeypatch.delenv("CLEAT_API_KEY", raising=False)
    worker.on("GET", "/api/workflows/r1", (200, {"id": "r1"}))
    CleatClient(worker.url, api_key="cleat_sk_x").get_workflow_status("r1")
    CleatClient(worker.url).get_workflow_status("r1")
    monkeypatch.setenv("CLEAT_API_KEY", "cleat_sk_env")
    CleatClient(worker.url).get_workflow_status("r1")
    got = [r[2].get("Authorization") for r in worker.requests]
    assert got == ["Bearer cleat_sk_x", None, "Bearer cleat_sk_env"]


def test_an_error_status_carries_its_status_and_detail(worker):
    worker.on("POST", "/api/workflows/w/start", (409, {"error": "key reused", "detail": "idempotency_key_input_mismatch"}))
    with pytest.raises(CleatAPIError) as e:
        CleatClient(worker.url).start_workflow("w", {}, idempotency_key="k")
    assert (e.value.status, e.value.detail, e.value.error) == (409, "idempotency_key_input_mismatch", "key reused")
    assert isinstance(e.value, RuntimeError)  # what every method raised before, so existing handlers still catch it


def test_an_unreachable_worker_is_a_cleat_api_error_with_no_status():
    with pytest.raises(CleatAPIError) as e:
        CleatClient("http://127.0.0.1:1", timeout=2).get_workflow_status("r")
    assert e.value.status == 0


def test_a_str_payload_is_sent_as_written_and_anything_else_as_json(worker):
    worker.on("POST", "/api/workflows/r/signal", (200, {}))
    c = CleatClient(worker.url)
    c.send_signal("r", "s", '{"approved": true}')
    c.send_signal("r", "s", {"amount": 100})
    c.send_signal("r", "s")
    sent = [json.loads(r[3])["payload"] for r in worker.requests]
    assert sent == ['{"approved": true}', '{"amount": 100}', "null"]


def test_a_name_with_a_question_mark_stays_one_path_segment(worker):
    worker.on("POST", "/api/workflows/a%3Fb/start", (201, {"id": "r"}))
    assert CleatClient(worker.url).start_workflow("a?b", {}) == "r"
    assert worker.requests[0][1] == "/api/workflows/a%3Fb/start"


def test_a_name_with_a_slash_is_refused_not_sent_to_another_route(worker):
    # The worker decodes %2F to "/" before it splits the path, so "a/b" would be read as two segments and answer 404 (measured
    # on the real worker, by the control in a_python_client_works_against_a_real_worker_test.go). It cannot be addressed, and is
    # refused before any request.
    with pytest.raises(ValueError):
        CleatClient(worker.url).start_workflow("a/b", {})
    assert worker.requests == []


def test_update_returns_the_handlers_result_not_the_202(worker):
    worker.on("POST", "/api/workflows/r/update/bump", (202, {"promise_id": "p1"}))
    worker.on(
        "GET",
        "/api/workflows/r/promises",
        _promises({"promise_id": "p1", "status": "pending"}),
        _promises({"promise_id": "p1", "status": "resolved", "result": '{"n": 3}'}),
    )
    assert CleatClient(worker.url).update("r", "bump", {}, poll_interval=0.01) == {"n": 3}


def test_a_refusing_handler_raises_with_its_reason(worker):
    worker.on("POST", "/api/workflows/r/update/bump", (202, {"promise_id": "p1"}))
    worker.on("GET", "/api/workflows/r/promises", _promises({"promise_id": "p1", "status": "rejected", "error_msg": "no stock"}))
    with pytest.raises(UpdateRejected) as e:
        CleatClient(worker.url).update("r", "bump", {}, poll_interval=0.01)
    assert e.value.error_msg == "no stock"


def test_an_update_nobody_answers_times_out(worker):
    worker.on("POST", "/api/workflows/r/update/bump", (202, {"promise_id": "p1"}))
    worker.on("GET", "/api/workflows/r/promises", _promises({"promise_id": "p1", "status": "pending"}))
    with pytest.raises(TimeoutError):
        CleatClient(worker.url).update("r", "bump", {}, timeout=0.3, poll_interval=0.05)


def test_another_updates_promise_is_not_mistaken_for_this_ones(worker):
    worker.on("POST", "/api/workflows/r/update/bump", (202, {"promise_id": "mine"}))
    worker.on(
        "GET",
        "/api/workflows/r/promises",
        _promises(
            {"promise_id": "theirs", "status": "resolved", "result": '"wrong"'},
            {"promise_id": "mine", "status": "resolved", "result": '"right"'},
        ),
    )
    assert CleatClient(worker.url).update("r", "bump", {}, poll_interval=0.01) == "right"


_PENDING = (409, {"error": "update already pending with name: bump", "detail": "update_already_pending"})


def test_a_pending_conflict_is_raised_unless_the_caller_asks_to_wait(worker):
    worker.on("POST", "/api/workflows/r/update/bump", _PENDING)
    with pytest.raises(CleatAPIError) as e:
        CleatClient(worker.url).update("r", "bump", {}, timeout=1)
    assert e.value.detail == "update_already_pending"


def test_retry_if_pending_waits_for_the_slot_and_then_answers(worker):
    worker.on("POST", "/api/workflows/r/update/bump", _PENDING, _PENDING, (202, {"promise_id": "p2"}))
    worker.on("GET", "/api/workflows/r/promises", _promises({"promise_id": "p2", "status": "resolved", "result": "7"}))
    assert CleatClient(worker.url).update("r", "bump", {}, retry_if_pending=True, poll_interval=0.01) == 7
    assert [r[0] for r in worker.requests].count("POST") == 3


def test_retry_if_pending_gives_up_at_the_timeout(worker):
    worker.on("POST", "/api/workflows/r/update/bump", _PENDING)
    with pytest.raises(TimeoutError):
        CleatClient(worker.url).update("r", "bump", {}, retry_if_pending=True, timeout=0.3, poll_interval=0.05)


def test_a_terminal_conflict_is_not_retried_even_when_asked(worker):
    worker.on("POST", "/api/workflows/r/update/bump", (409, {"error": "workflow is done and cannot accept updates"}))
    with pytest.raises(CleatAPIError):
        CleatClient(worker.url).update("r", "bump", {}, retry_if_pending=True, timeout=1)
    assert len(worker.requests) == 1


def test_list_sends_the_filters_and_falls_back_to_the_page_length_without_a_total(worker):
    worker.on("GET", "/api/workflows", (200, [{"id": "a"}]))
    runs, total = CleatClient(worker.url).list("order", state={"order_id": '"ord-42"'}, limit=1, offset=2)
    path = worker.requests[0][1]
    assert runs == [{"id": "a"}]
    assert total == 1
    for want in ("def_name=order", "limit=1", "offset=2", "state.order_id=%22ord-42%22"):
        assert want in path, path


def test_list_sends_the_state_operators_and_the_request_for_state(worker):
    worker.on("GET", "/api/workflows", (200, [{"id": "a", "state": {"status": "open"}}]))
    runs, total = CleatClient(worker.url).list(
        state={"order_id": "1"},
        state_ne={"status": "closed"},
        state_in={"kind": ["a", "b,c"]},
        state_not_in={"owner": ["x", "y"]},
        include_state=True,
        state_keys=["status", "owner"],
    )
    assert runs == [{"id": "a", "state": {"status": "open"}}]
    assert total == 1
    query = worker.requests[0][1].split("?", 1)[1]
    got = urllib.parse.parse_qsl(query, keep_blank_values=True)
    assert sorted(got) == sorted(
        [
            ("state.order_id", "1"),
            ("state_ne.status", "closed"),
            ("state_in.kind", "a"),
            ("state_in.kind", "b,c"),  # a comma is part of a value, not a separator
            ("state_not_in.owner", "x"),
            ("state_not_in.owner", "y"),
            ("include", "state"),
            ("state_keys", "status,owner"),
        ]
    )


def test_list_asks_for_nothing_extra_by_default(worker):
    worker.on("GET", "/api/workflows", (200, []))
    CleatClient(worker.url).list("order")
    assert worker.requests[0][1] == "/api/workflows?def_name=order"


def test_list_page_returns_the_cursor_the_worker_sent_and_the_total(worker):
    worker.on("GET", "/api/workflows", (200, [{"id": "a"}], {"X-Total-Count": "7", "X-Next-Cursor": "c2"}))
    page = CleatClient(worker.url).list_page("order", limit=1, order_by="created_at", direction="asc")
    assert (page.runs, page.total, page.next_cursor) == ([{"id": "a"}], 7, "c2")
    got = urllib.parse.parse_qsl(worker.requests[0][1].split("?", 1)[1])
    assert sorted(got) == sorted(
        [("def_name", "order"), ("limit", "1"), ("order_by", "created_at"), ("direction", "asc")]
    )


def test_list_page_has_no_cursor_on_the_last_page(worker):
    # No X-Next-Cursor header is None, so a loop ending on `next_cursor is None` ends on the worker's say-so.
    worker.on("GET", "/api/workflows", (200, [{"id": "a"}], {"X-Total-Count": "1"}))
    assert CleatClient(worker.url).list_page(order_by="created_at").next_cursor is None


def test_list_page_sends_the_cursor_back_unchanged(worker):
    worker.on("GET", "/api/workflows", (200, []))
    CleatClient(worker.url).list_page("order", limit=50, cursor="eyJ2IjoxfQ+/=")
    got = dict(urllib.parse.parse_qsl(worker.requests[0][1].split("?", 1)[1]))
    assert got["cursor"] == "eyJ2IjoxfQ+/="


def test_list_page_asks_for_no_order_unless_given_one(worker):
    worker.on("GET", "/api/workflows", (200, []))
    CleatClient(worker.url).list_page("order")
    assert worker.requests[0][1] == "/api/workflows?def_name=order"


def test_a_worker_refusal_of_an_order_is_raised_with_its_message(worker):
    worker.on("GET", "/api/workflows", (400, {"error": "state order key is not declared: status requires --sortable-state-key"}))
    with pytest.raises(CleatAPIError, match="--sortable-state-key"):
        CleatClient(worker.url).list_page(order_by="state.status")


def test_list_keeps_returning_a_pair_and_sends_nothing_new(worker):
    worker.on("GET", "/api/workflows", (200, [{"id": "a"}], {"X-Next-Cursor": "c2"}))
    runs, total = CleatClient(worker.url).list("order")
    assert (runs, total) == ([{"id": "a"}], 1)
    assert worker.requests[0][1] == "/api/workflows?def_name=order"


def test_start_workflow_result_returns_the_runs_created_at_and_status(worker):
    # cleat#4548: an original carries the run's own creation time, so the app needs no second GET.
    worker.on(
        "POST",
        "/api/workflows/w/start",
        (201, {"id": "r1", "idempotent_replay": False, "status": "ready", "created_at": "2026-11-30T12:34:56.123456789Z"}),
    )
    got = CleatClient(worker.url).start_workflow_result("w", {"a": 1}, idempotency_key="k")
    assert (got.id, got.idempotent_replay, got.status, got.created_at) == (
        "r1",
        False,
        "ready",
        "2026-11-30T12:34:56.123456789Z",  # kept as sent: nanoseconds do not survive datetime.fromisoformat
    )
    method, path, headers, body = worker.requests[0]
    assert (method, path) == ("POST", "/api/workflows/w/start")
    assert headers.get("Idempotency-Key") == "k" and json.loads(body) == {"input": {"a": 1}}


def test_start_workflow_result_reads_a_replay_and_an_old_worker_without_inventing_fields(worker):
    worker.on("POST", "/api/workflows/w/start", (201, {"id": "r1", "idempotent_replay": True, "status": "done"}))
    replay = CleatClient(worker.url).start_workflow_result("w", {})
    assert (replay.idempotent_replay, replay.status, replay.created_at) == (True, "done", None)
    # A worker older than the change sends {"id": ...} and a flag; there is nothing to read, and nothing is made up.
    worker.on("POST", "/api/workflows/w/start", (201, {"id": "r2", "idempotent_replay": False}))
    old = CleatClient(worker.url).start_workflow_result("w", {})
    assert (old.id, old.status, old.created_at) == ("r2", None, None)


def test_start_workflow_still_returns_only_the_id(worker):
    worker.on("POST", "/api/workflows/w/start", (201, {"id": "r1", "idempotent_replay": False, "status": "ready", "created_at": "x"}))
    assert CleatClient(worker.url).start_workflow("w", {}) == "r1"


def test_start_workflow_result_refuses_an_answer_that_names_no_run(worker):
    worker.on("POST", "/api/workflows/w/start", (201, {"status": "ready"}))
    with pytest.raises(CleatAPIError, match="missing the run id"):
        CleatClient(worker.url).start_workflow_result("w", {})


def test_state_keys_alone_asks_for_state(worker):
    worker.on("GET", "/api/workflows", (200, []))
    CleatClient(worker.url).list(state_keys=["a"])
    assert ("include", "state") in urllib.parse.parse_qsl(worker.requests[0][1].split("?", 1)[1])


def test_a_set_given_as_one_string_is_refused_before_it_is_sent(worker):
    # "open" would otherwise be sent as four one-letter values, which selects nothing and reads as "no such run".
    with pytest.raises(TypeError, match="list of values"):
        CleatClient(worker.url).list(state_in={"status": "open"})
    assert worker.requests == []


def test_an_empty_set_is_refused_before_it_is_sent(worker):
    # Sent as nothing, it would be read as no condition: every run, for a caller who built the set from an empty list.
    for kwargs in ({"state_in": {"status": []}}, {"state_not_in": {"status": ()}}):
        with pytest.raises(ValueError, match="no values"):
            CleatClient(worker.url).list(**kwargs)
    assert worker.requests == []


def test_get_query_state_decodes_json_and_reads_unset_as_none(worker):
    worker.on("GET", "/api/workflows/r/query", (200, {"key": "k", "value": '{"a": 1}'}))
    assert CleatClient(worker.url).get_query_state("r", "k") == {"a": 1}
    worker.on("GET", "/api/workflows/r/query", (200, {"key": "k", "value": ""}))
    assert CleatClient(worker.url).get_query_state("r", "k") is None


# ---- cleat#4552: the version of what a read returned, and waiting for one ----


def test_query_with_version_returns_the_state_and_the_version_it_was_read_at(worker):
    worker.on("GET", "/api/workflows/r/query", (200, {"state": {"a": '{"n": 1}', "b": "plain"}, "state_version": 4}))
    got = CleatClient(worker.url).query_with_version("r")
    assert got.state == {"a": {"n": 1}, "b": "plain"}
    assert got.state_version == 4
    assert worker.requests[-1][1] == "/api/workflows/r/query"  # asking for no version sends no query


def test_a_version_of_zero_is_sent_and_returned_not_dropped_as_unset(worker):
    worker.on("GET", "/api/workflows/r/query", (200, {"state": {}, "state_version": 0}))
    got = CleatClient(worker.url).query_with_version("r", min_state_version=0, wait_ms=0)
    assert got.state_version == 0
    assert worker.requests[-1][1] == "/api/workflows/r/query?min_state_version=0&wait_ms=0"


def test_a_worker_that_sends_no_version_is_not_read_as_version_zero(worker):
    worker.on("GET", "/api/workflows/r/query", (200, {"state": {"a": "b"}}))
    assert CleatClient(worker.url).query_with_version("r").state_version is None


def test_the_two_refusals_of_a_version_wait_are_told_apart_by_detail(worker):
    worker.on("GET", "/api/workflows/r/query", (409, {"error": "x", "detail": "state_version_not_reached", "state_version": 1}))
    with pytest.raises(CleatAPIError) as not_reached:
        CleatClient(worker.url).query_with_version("r", min_state_version=3)
    assert (not_reached.value.status, not_reached.value.detail) == (409, "state_version_not_reached")

    worker.on("GET", "/api/workflows/r/query", (409, {"error": "x", "detail": "state_version_unreachable", "state_version": 1}))
    with pytest.raises(CleatAPIError) as unreachable:
        CleatClient(worker.url).query_with_version("r", min_state_version=3)
    assert unreachable.value.detail == "state_version_unreachable"

    worker.on("GET", "/api/workflows/r/query", (429, {"error": "x", "detail": "state_version_waiters_exceeded"}))
    with pytest.raises(CleatAPIError) as busy:
        CleatClient(worker.url).query_with_version("r", min_state_version=3)
    assert busy.value.status == 429


def test_get_workflow_status_can_wait_for_a_version_and_still_returns_the_run(worker):
    worker.on("GET", "/api/workflows/r", (200, {"id": "r", "status": "running", "state_version": 7}))
    got = CleatClient(worker.url).get_workflow_status("r", min_state_version=7, wait_ms=1000)
    assert got["state_version"] == 7
    assert worker.requests[-1][1] == "/api/workflows/r?min_state_version=7&wait_ms=1000"
    CleatClient(worker.url).get_workflow_status("r")
    assert worker.requests[-1][1] == "/api/workflows/r"
