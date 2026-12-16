"""External client API for the Cleat durable execution framework.

Provides the :class:`CleatClient` class for programmatically interacting with
workflows from outside the WASM runtime.  This client communicates with the
Cleat worker via its REST API.

Usage::

    from cleat_sdk.client import CleatClient

    client = CleatClient(base_url="http://localhost:8080", api_key="cleat_sk_...")

    # Start a workflow
    run_id = client.start_workflow(
        "order_workflow",
        {"order_id": "ord-42", "items": ["item-1"]},
    )

    # Send a signal to a running workflow
    client.send_signal(run_id, "payment_received", {"amount": 100})

    # Send an update and wait for the handler's answer
    result = client.update(run_id, "bump", {"by": 1}, timeout=30)

    # Resolve a durable promise the workflow is waiting on
    client.resolve_promise(run_id, "promise-abc-123", json.dumps({"approved": True}))

    # Read what a run published
    state = client.get_query_state(run_id, "status")

    # Find runs by what they published
    runs, total = client.list("order_workflow", state={"order_id": "ord-42"})

The routes and bodies here are the worker's (``cmd/cleat-worker/server.go``), and
``python-sdk/tests/live/`` is exercised against a real worker by
``cmd/cleat-worker/a_python_client_works_against_a_real_worker_test.go`` so it
cannot drift from them again (cleat#4544).
"""

from __future__ import annotations

import json
import os
import time
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Sequence
from dataclasses import dataclass
from typing import Any


@dataclass(frozen=True)
class ListPage:
    """One page of :meth:`CleatClient.list_page`.

    ``runs`` is the page, ``total`` the worker's ``X-Total-Count`` for the whole
    filter, and ``next_cursor`` the ``X-Next-Cursor`` to pass as ``cursor=`` for
    the page after this one. ``next_cursor`` is ``None`` on a page shorter than
    ``limit``, which is the last page; a page of exactly ``limit`` runs that is
    also the last yields a cursor whose page is empty.
    """

    runs: list[dict]
    total: int
    next_cursor: str | None


@dataclass(frozen=True)
class StartResult:
    """What a start answers (:meth:`CleatClient.start_workflow_result`).

    ``id`` is the run, and on a replay the ORIGINAL run's. ``idempotent_replay``
    is ``False`` when this call created the run and ``True`` when an earlier call
    under the same idempotency key did. ``status`` is the run's status when the
    worker read it to answer: usually ``"ready"`` for a run just created, but a
    worker may already have claimed it, and ``"unknown"`` means the worker could
    not read the run back, which is "ask again" and never "finished". ``created_at``
    is the run's creation time, the value the listing orders by, as the RFC 3339
    string the worker sent (up to nanoseconds, which :func:`datetime.fromisoformat`
    does not take); it is ``None`` when the worker sent none, because it is older
    than cleat#4548 or could not read the run back. It is never made up here.
    """

    id: str
    idempotent_replay: bool
    status: str | None
    created_at: str | None


@dataclass(frozen=True)
class QueryResult:
    """What a read of a run's published state answers (:meth:`CleatClient.query_with_version`).

    ``state`` is every key the run published, as ``{key: value}`` with values parsed from JSON.
    ``state_version`` is how many writes have changed that state: ``0`` until the run first
    publishes, and ``None`` when the worker sent none because it is older than cleat#4552, which
    is never read as ``0``. The worker reads the version BEFORE the state, so the state is at
    least as new as the version says. Pass it back as ``min_state_version`` to read "state at
    least this new".
    """

    state: dict[str, Any]
    state_version: int | None


class CleatAPIError(RuntimeError):
    """The worker answered a request with an error status.

    Subclasses ``RuntimeError``, which is what every method raised before
    cleat#4544, so existing ``except RuntimeError`` still catches it.

    Attributes
    ----------
    status : int
        The HTTP status, or 0 when no response was received.
    error : str
        The worker's ``error`` text, or the raw body when it was not JSON.
    detail : str
        The worker's machine-readable ``detail`` where it sends one, for example
        ``update_already_pending`` or ``idempotency_key_input_mismatch``; ``""``
        otherwise. Branch on this, not on the message text.
    """

    def __init__(self, message: str, status: int = 0, error: str = "", detail: str = "") -> None:
        super().__init__(message)
        self.status = status
        self.error = error
        self.detail = detail


class UpdateRejected(RuntimeError):
    """An update handler refused the update; ``error_msg`` is its reason."""

    def __init__(self, update_name: str, promise_id: str, error_msg: str) -> None:
        super().__init__(f"update {update_name!r} was rejected: {error_msg}")
        self.update_name = update_name
        self.promise_id = promise_id
        self.error_msg = error_msg


def _payload_text(payload: Any) -> str:
    """The payload as the text the worker carries: a ``str`` is taken to be that text already (so
    ``'{"approved": true}'`` is sent as written), anything else is serialised with ``json.dumps``."""
    return payload if isinstance(payload, str) else json.dumps(payload)


def _decode_json_or_text(raw: str) -> Any:
    """A stored value is a JSON document in a string; fall back to the text."""
    try:
        return json.loads(raw)
    except (TypeError, ValueError):
        return raw


class CleatClient:
    """Client for interacting with the Cleat worker's REST API.

    Starts workflows, sends signals and updates, resolves promises, reads
    published state, lists runs and checks status.

    Parameters
    ----------
    base_url : str
        Base URL of the Cleat worker (e.g., ``"http://localhost:8080"``).
    timeout : float
        Request timeout in seconds.  Default 30.
    api_key : str or None
        The tenant's API key (``cleat_sk_...``), sent as
        ``Authorization: Bearer <key>``. When ``None`` it is read from the
        ``CLEAT_API_KEY`` environment variable, and when that is unset no
        header is sent, which a worker that has authentication on answers 401.
    """

    def __init__(
        self,
        base_url: str = "http://localhost:8080",
        timeout: float = 30.0,
        api_key: str | None = None,
    ) -> None:
        self._base_url = base_url.rstrip("/")
        self._timeout = timeout
        self._api_key = api_key if api_key is not None else (os.environ.get("CLEAT_API_KEY") or None)

    # ------------------------------------------------------------------
    # Internal helpers
    # ------------------------------------------------------------------

    def _request_full(
        self,
        method: str,
        path: str,
        body: str | None = None,
        headers: dict[str, str] | None = None,
    ) -> tuple[int, str, Any]:
        """Make an HTTP request and return ``(status, body, response_headers)``.

        Raises
        ------
        CleatAPIError
            If the worker answers an error status, or cannot be reached.
        """
        url = f"{self._base_url}{path}"
        data = body.encode("utf-8") if body is not None else None
        hdrs: dict[str, str] = {}
        if body is not None:
            hdrs["Content-Type"] = "application/json"
        if self._api_key:
            hdrs["Authorization"] = f"Bearer {self._api_key}"
        hdrs.update(headers or {})
        req = urllib.request.Request(url, data=data, method=method, headers=hdrs)
        try:
            with urllib.request.urlopen(req, timeout=self._timeout) as resp:
                return (resp.status, resp.read().decode("utf-8"), resp.headers)
        except urllib.error.HTTPError as e:
            error_body = e.read().decode("utf-8", errors="replace")
            error, detail = error_body, ""
            try:
                doc = json.loads(error_body)
                if isinstance(doc, dict):
                    error = str(doc.get("error", error_body))
                    detail = str(doc.get("detail", ""))
            except ValueError:
                pass
            raise CleatAPIError(
                f"Cleat API error {e.code} for {method} {path}: {error_body}",
                status=e.code,
                error=error,
                detail=detail,
            ) from e
        except urllib.error.URLError as e:
            raise CleatAPIError(f"Cleat API request failed for {method} {path}: {e.reason}") from e

    def _request(
        self,
        method: str,
        path: str,
        body: str | None = None,
        headers: dict[str, str] | None = None,
    ) -> tuple[int, str]:
        """:meth:`_request_full` without the response headers."""
        status, text, _ = self._request_full(method, path, body, headers)
        return status, text

    @staticmethod
    def _seg(value: str) -> str:
        """One URL path segment.

        ``?`` and ``#`` are percent-encoded, so a name carrying them stays one segment. ``/`` cannot be
        addressed at all: the worker decodes ``%2F`` back to ``/`` before it splits the path, so a name with
        one reaches a different route (measured on the real worker by the control in
        ``a_python_client_works_against_a_real_worker_test.go``: ``a%2Fb`` answers 404). It is refused here with a ``ValueError`` rather than sent to a route it was not meant for.
        """
        if "/" in value:
            raise ValueError(f"{value!r} contains '/', which the worker cannot address in a URL path segment")
        return urllib.parse.quote(value, safe="")

    # ------------------------------------------------------------------
    # Public API
    # ------------------------------------------------------------------

    def start_workflow(
        self,
        name: str,
        input: Any,
        idempotency_key: str | None = None,
    ) -> str:
        """Start a new workflow execution.

        ``POST /api/workflows/{name}/start`` with ``{"input": ...}``; the
        idempotency key travels in the ``Idempotency-Key`` header, which is
        where the worker reads it.

        Parameters
        ----------
        name : str
            The workflow definition name (matches ``@cleat_entry``).
        input : Any
            Input payload (JSON-serialisable).
        idempotency_key : str or None
            Optional idempotency key for deduplication. A repeat of the same
            key with the same input returns the original run's id; the same key
            with a different input is refused (``detail`` is
            ``idempotency_key_input_mismatch``).

        Returns
        -------
        str
            The run ID of the started workflow.

        Raises
        ------
        CleatAPIError
            If the worker returns an error.
        """
        return self.start_workflow_result(name, input, idempotency_key).id

    def start_workflow_result(
        self,
        name: str,
        input: Any,
        idempotency_key: str | None = None,
    ) -> StartResult:
        """:meth:`start_workflow`, returning everything the worker answered.

        Takes the same arguments and makes the same request. Use it when the run
        is the app's record: ``created_at`` is the run's own creation time, the
        value the listing orders by, so "created, here it is" needs no second
        ``GET`` and no clock of the app's own (which can disagree with that order).

        Returns
        -------
        StartResult
            ``id``, ``idempotent_replay``, ``status`` and ``created_at``; see
            :class:`StartResult` for what each means and when it is absent.

        Raises
        ------
        CleatAPIError
            If the worker returns an error, or its answer names no run.
        """
        headers = {"Idempotency-Key": idempotency_key} if idempotency_key is not None else None
        _status, response, _ = self._request_full(
            "POST",
            f"/api/workflows/{self._seg(name)}/start",
            json.dumps({"input": input}),
            headers,
        )
        data = json.loads(response)
        run_id = data.get("run_id") or data.get("id", "")
        if not run_id:
            raise CleatAPIError(f"start_workflow response missing the run id: {response}")
        return StartResult(
            id=run_id,
            idempotent_replay=bool(data.get("idempotent_replay", False)),
            status=data.get("status"),
            created_at=data.get("created_at"),
        )

    def send_signal(
        self,
        run_id: str,
        signal_name: str,
        payload: Any = None,
    ) -> None:
        """Send a signal to a running workflow.

        ``POST /api/workflows/{id}/signal`` with ``{"signal_name", "payload"}``,
        where ``payload`` is the text of the value given here: a ``str`` is sent
        as written (it is taken to be JSON text already), anything else is
        serialised with ``json.dumps``.

        Parameters
        ----------
        run_id : str
            The workflow run ID.
        signal_name : str
            The signal name.
        payload : Any
            Signal payload: a ``str`` of JSON text, or a JSON-serialisable value.
            ``None`` sends ``null``.

        Raises
        ------
        CleatAPIError
            If the worker returns an error.
        """
        self._request(
            "POST",
            f"/api/workflows/{self._seg(run_id)}/signal",
            json.dumps({"signal_name": signal_name, "payload": _payload_text(payload)}),
        )

    def resolve_promise(self, run_id: str, promise_id: str, value: str) -> None:
        """Resolve a durable promise with a value.

        ``POST /api/workflows/{run_id}/promises/{promise_id}/resolve``. The run
        id is the OWNING workflow's: the promise id alone is not addressable.

        Parameters
        ----------
        run_id : str
            The run that owns the promise.
        promise_id : str
            The promise ID to resolve.
        value : str
            The JSON text to resolve the promise with.

        Raises
        ------
        CleatAPIError
            If the worker returns an error.
        """
        self._request(
            "POST",
            f"/api/workflows/{self._seg(run_id)}/promises/{self._seg(promise_id)}/resolve",
            json.dumps({"result": value}),
        )

    def get_query_state(self, run_id: str, key: str) -> Any:
        """Get one queryable state value a workflow published.

        ``GET /api/workflows/{id}/query?key=...``.

        Returns
        -------
        Any
            The value parsed from JSON (the text itself when it is not JSON),
            or ``None`` when the run has published nothing under ``key``.

        Raises
        ------
        CleatAPIError
            If the worker returns an error (for example 404 for an unknown run).
        """
        _status, response = self._request(
            "GET",
            f"/api/workflows/{self._seg(run_id)}/query?key={urllib.parse.quote(key, safe='')}",
        )
        value = json.loads(response).get("value", "")
        return _decode_json_or_text(value) if value != "" else None

    def query(self, run_id: str) -> dict[str, Any]:
        """Everything a run has published, as ``{key: value}`` (values parsed from JSON).

        ``GET /api/workflows/{id}/query`` with no ``key``.
        """
        _status, response = self._request("GET", f"/api/workflows/{self._seg(run_id)}/query")
        state = json.loads(response).get("state") or {}
        return {k: _decode_json_or_text(v) for k, v in state.items()}

    def query_with_version(
        self,
        run_id: str,
        *,
        min_state_version: int | None = None,
        wait_ms: int | None = None,
    ) -> QueryResult:
        """Everything a run has published, with the version it was read at, optionally waiting for a version.

        ``GET /api/workflows/{id}/query``. With ``min_state_version`` the worker waits until the run's published
        state is at least that new (``wait_ms`` bounds it: default 5000, at most 30000, ``0`` reads once and does
        not wait) and then answers.

        Raises
        ------
        CleatAPIError
            With ``detail == "state_version_not_reached"`` (status 409) when the wait ended with the run still
            below the version and still able to publish: ask again. With ``detail == "state_version_unreachable"``
            (409) when the run has settled below it: asking again never helps. With status 429 when the worker is
            already holding as many waits as it allows; that says nothing about the run. Branch on ``detail``.
        """
        path = f"/api/workflows/{self._seg(run_id)}/query"
        if min_state_version is not None:
            params = [("min_state_version", str(int(min_state_version)))]
            if wait_ms is not None:
                params.append(("wait_ms", str(int(wait_ms))))
            path += "?" + urllib.parse.urlencode(params)
        _status, response = self._request("GET", path)
        body = json.loads(response)
        state = body.get("state") or {}
        version = body.get("state_version")
        return QueryResult(
            state={k: _decode_json_or_text(v) for k, v in state.items()},
            state_version=int(version) if version is not None else None,
        )

    def get_workflow_status(
        self,
        run_id: str,
        *,
        min_state_version: int | None = None,
        wait_ms: int | None = None,
    ) -> dict:
        """Get the current status of a workflow.

        With ``min_state_version`` the worker first waits until the run's published state is at least that new
        (see :meth:`query_with_version` for the bound and the refusals), so a status read right after an update
        answers with the state that update published.

        Returns
        -------
        dict
            The run as the worker reports it: ``id``, ``status``, ``result``,
            ``error``, ``generation`` and timestamps, and ``state_version`` (how many
            writes have changed the state the run published; absent from a worker older
            than cleat#4552).

        Raises
        ------
        CleatAPIError
            If the worker returns an error.
        """
        path = f"/api/workflows/{self._seg(run_id)}"
        if min_state_version is not None:
            params = [("min_state_version", str(int(min_state_version)))]
            if wait_ms is not None:
                params.append(("wait_ms", str(int(wait_ms))))
            path += "?" + urllib.parse.urlencode(params)
        _status, response = self._request("GET", path)
        return json.loads(response)

    def list(
        self,
        def_name: str | None = None,
        state: dict[str, str] | None = None,
        status: str | None = None,
        limit: int | None = None,
        offset: int | None = None,
        *,
        state_ne: dict[str, str] | None = None,
        state_in: dict[str, Sequence[str]] | None = None,
        state_not_in: dict[str, Sequence[str]] | None = None,
        include_state: bool = False,
        state_keys: Sequence[str] | None = None,
    ) -> tuple[list[dict], int]:
        """List runs, newest first, with the total that match.

        ``GET /api/workflows``.

        Parameters
        ----------
        def_name : str or None
            Only runs of this workflow definition.
        state : dict or None
            Only runs whose published state has every ``key: value`` given
            (``state.<key>=<value>`` on the wire). A worker that encrypts
            published state answers 422 for this unless it was started with a
            search window.
        status : str or None
            Only runs in this status.
        limit, offset : int or None
            The page. The worker's default is 100 and its ceiling is 1000.
        state_ne : dict or None
            Only runs that did NOT publish ``key: value`` (``state_ne.<key>``).
            This includes a run that never published the key at all.
        state_in : dict or None
            ``{key: [value, ...]}``: only runs that published the key with one of
            the values (``state_in.<key>``, once per value). A run that never
            published the key is not selected.
        state_not_in : dict or None
            ``{key: [value, ...]}``: only runs whose value for the key is none of
            these, including a run that never published it (``state_not_in.<key>``).
        include_state : bool
            Return each run's published state in its ``state`` field, as the
            strings the run published (decode JSON yourself, or use
            :meth:`query` for one run). A run that published nothing has no
            ``state`` field, and one whose stored state could not be read has
            ``state_unreadable`` set instead. One request and one audit row for
            the page, not one more per run.
        state_keys : sequence of str or None
            Only these keys in each run's ``state`` (implies ``include_state``).

        The four state conditions (``state``, ``state_ne``, ``state_in``,
        ``state_not_in``) count together, at most 4 keys across them, and a set
        holds at most 20 values; the worker answers 400 for more.

        Returns
        -------
        tuple[list[dict], int]
            ``(runs, total)``, where ``total`` is the worker's ``X-Total-Count``
            for the whole filter, not the length of this page.
        """
        page = self.list_page(
            def_name,
            state,
            status,
            limit,
            offset,
            state_ne=state_ne,
            state_in=state_in,
            state_not_in=state_not_in,
            include_state=include_state,
            state_keys=state_keys,
        )
        return page.runs, page.total

    def list_page(
        self,
        def_name: str | None = None,
        state: dict[str, str] | None = None,
        status: str | None = None,
        limit: int | None = None,
        offset: int | None = None,
        *,
        state_ne: dict[str, str] | None = None,
        state_in: dict[str, Sequence[str]] | None = None,
        state_not_in: dict[str, Sequence[str]] | None = None,
        include_state: bool = False,
        state_keys: Sequence[str] | None = None,
        order_by: str | None = None,
        direction: str | None = None,
        cursor: str | None = None,
    ) -> ListPage:
        """:meth:`list`, ordered with pagination and an optional next cursor.

        ``GET /api/workflows``. Takes every argument :meth:`list` takes, and:

        Parameters
        ----------
        order_by : str or None
            Defaults to ``"created_at"``. Use ``"state.<key>"`` for a key declared
            with ``--sortable-state-key`` by a visible workflow version. State
            ordering refuses redaction. On unsealed deployments it uses cursor
            pagination, and sharded PostgreSQL requires eligible ID columns.
            On a single PostgreSQL store with local sealing and the window
            enabled, state ordering sorts the newest window and uses offsets.
        direction : str or None
            ``"desc"`` (default) or ``"asc"``. State values compare by up to 512
            UTF-8 bytes with trailing zero bytes removed. Absent values sort last
            in both directions. Ties break by run ID and then shard name in the
            requested direction.
        cursor : str or None
            The ``next_cursor`` of the previous page: the page after it. A cursor
            is a position in the listing and does not shift when a run arrives at
            the front, which an ``offset`` does. It is for one listing: the same
            filter, order and direction (a different ``limit`` is fine), and it cannot be
            combined with ``offset``; the worker answers 400 for either.

        A complete state-order cursor traversal returns continuously matching runs
        with stable sort values once. Changes to a run's value or filter
        membership can cause it to repeat or be missed. On sharded deployments
        the run identity includes its shard.

        A worker that encrypts published state answers a state filter by
        searching a window of recent runs. With the default created-at order,
        the window is newest first and refuses ascending order and cursors.
        With state order the window accepts both directions, answers 400
        for a cursor, and returns an offset page with no next cursor.

        Returns
        -------
        ListPage
            ``runs``, ``total`` and ``next_cursor``. On the cursor route, loop until ``next_cursor``
            is ``None``::

                page = client.list_page(def_name="intake", order_by="created_at",
                                        direction="asc", limit=100)
                while True:
                    handle(page.runs)
                    if page.next_cursor is None:
                        break
                    page = client.list_page(def_name="intake", order_by="created_at",
                                            direction="asc", limit=100,
                                            cursor=page.next_cursor)
        """
        params: list[tuple[str, str]] = []
        if def_name is not None:
            params.append(("def_name", def_name))
        if status is not None:
            params.append(("status", status))
        if limit is not None:
            params.append(("limit", str(limit)))
        if offset is not None:
            params.append(("offset", str(offset)))
        for k, v in (state or {}).items():
            params.append((f"state.{k}", v))
        for k, v in (state_ne or {}).items():
            params.append((f"state_ne.{k}", v))
        for name, sets in (("state_in", state_in), ("state_not_in", state_not_in)):
            for k, values in (sets or {}).items():
                if isinstance(values, str):
                    raise TypeError(f"{name}[{k!r}] must be a list of values, not one string")
                if not values:
                    # Nothing would be sent, which the worker reads as no condition: every run, for a caller who
                    # built an empty set by accident. A set with no value is a bug in the caller, so it fails here.
                    raise ValueError(f"{name}[{k!r}] has no values; an empty set would select every run, not none")
                params.extend((f"{name}.{k}", v) for v in values)
        if include_state or state_keys:
            params.append(("include", "state"))
        if state_keys:
            params.append(("state_keys", ",".join(state_keys)))
        if order_by is not None:
            params.append(("order_by", order_by))
        if direction is not None:
            params.append(("direction", direction))
        if cursor is not None:
            params.append(("cursor", cursor))
        qs = urllib.parse.urlencode(params)
        _status, response, headers = self._request_full("GET", "/api/workflows" + (f"?{qs}" if qs else ""))
        runs = json.loads(response)
        total = headers.get("X-Total-Count")
        return ListPage(
            runs=runs,
            total=int(total) if total is not None else len(runs),
            next_cursor=headers.get("X-Next-Cursor") or None,
        )

    def send_update(
        self,
        run_id: str,
        update_name: str,
        payload: Any,
    ) -> dict:
        """Send an update to a running workflow and return WITHOUT its result.

        Updates are like signals but carry a response from the workflow. This
        method only submits the request: the worker answers ``202`` with the id
        of a promise the handler will settle, and this returns that body
        (``{"promise_id": ...}``). Use :meth:`update` to wait for the result.

        Parameters
        ----------
        run_id : str
            The workflow run ID.
        update_name : str
            The update handler name (matches a registered update handler).
        payload : Any
            Update payload: a ``str`` of JSON text, or a JSON-serialisable value.

        Returns
        -------
        dict
            ``{"promise_id": str}``.

        Raises
        ------
        CleatAPIError
            If the worker returns an error. ``409`` with ``detail``
            ``update_already_pending`` means an update of this name is already
            in flight; a finished run also answers ``409``.
        """
        _status, response = self._request(
            "POST",
            f"/api/workflows/{self._seg(run_id)}/update/{self._seg(update_name)}",
            _payload_text(payload),
        )
        return json.loads(response)

    def update(
        self,
        run_id: str,
        update_name: str,
        payload: Any,
        timeout: float = 30.0,
        poll_interval: float = 0.2,
        retry_if_pending: bool = False,
    ) -> Any:
        """Send an update and wait for the handler's result.

        Posts the update (:meth:`send_update`), then polls
        ``GET /api/workflows/{id}/promises`` until the update's promise settles.
        The worker has no blocking wait yet (cleat#4513), so this polls.

        Parameters
        ----------
        timeout : float
            Seconds to wait in total, including any retry. Default 30.
        poll_interval : float
            Seconds between polls.
        retry_if_pending : bool
            One update of a name may be in flight at a time, and a second is
            refused ``409 update_already_pending``. When ``True`` that refusal
            is retried until ``timeout``; when ``False`` it is raised.

        Returns
        -------
        Any
            The handler's result, parsed from JSON.

        Raises
        ------
        UpdateRejected
            The handler refused; ``error_msg`` carries its reason.
        TimeoutError
            Nothing settled the promise within ``timeout``. The update may
            still be applied afterwards: this is a limit on waiting, not a
            cancellation.
        CleatAPIError
            Any other error status.
        """
        deadline = time.monotonic() + timeout
        while True:
            try:
                promise_id = self.send_update(run_id, update_name, payload)["promise_id"]
                break
            except CleatAPIError as e:
                if not (retry_if_pending and e.status == 409 and e.detail == "update_already_pending"):
                    raise
                if time.monotonic() >= deadline:
                    raise TimeoutError(
                        f"update {update_name!r} on {run_id} stayed refused as already pending for {timeout}s"
                    ) from e
                time.sleep(poll_interval)

        while True:
            _status, response = self._request("GET", f"/api/workflows/{self._seg(run_id)}/promises")
            for p in json.loads(response):
                if p.get("promise_id") != promise_id:
                    continue
                if p.get("status") == "resolved":
                    return _decode_json_or_text(p.get("result", ""))
                if p.get("status") == "rejected":
                    raise UpdateRejected(update_name, promise_id, p.get("error_msg", ""))
            if time.monotonic() >= deadline:
                raise TimeoutError(
                    f"update {update_name!r} on {run_id} (promise {promise_id}) was not answered within {timeout}s"
                )
            time.sleep(poll_interval)
