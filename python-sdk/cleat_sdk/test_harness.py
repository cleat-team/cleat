"""
Mock HostCalls subclass with configurable stubs for WASM-free testing.

Provides the :class:`CleatTestHarness` class, a drop-in replacement for
:class:`HostCalls` that records all calls and lets you stub responses,
deliver signals manually, and control the simulated clock without
compiling to WASM or running a host runtime.

Usage::

    from cleat_sdk.test_harness import CleatTestHarness

    def test_my_workflow():
        h = CleatTestHarness()

        # Stub a durable call response
        h.stub_call("greeter", "Greet", '{"greeting": "Hello, World"}')

        # Run the workflow function directly (no WASM needed)
        result = my_workflow(h, GreetingRequest(name="World"))

        # Assert the call was actually made
        assert h.call_count("greeter", "Greet") == 1
        assert result == '{"greeting": "Hello, World"}'

Replay regression (cleat#5322)
------------------------------

``enable_replay()`` records every host call the workflow makes -- its identity,
its arguments and its result; ``start_replay()`` switches to replay; and
``assert_replay_divergence(n)`` fails unless exactly ``n`` calls had no recorded
counterpart. Run the workflow, ``start_replay()``, run it again, and
``assert_replay_divergence(0)`` says the second run made the same calls as the
first. A change that adds or alters a call (a different argument, a new
operation) is a divergence::

    h = CleatTestHarness()
    h.stub_call("payments", "charge", '{"ok": true}')
    h.enable_replay()
    my_workflow(h, order)              # recorded
    h.start_replay()
    my_workflow(h, order)              # replayed
    h.assert_replay_divergence(0)

This mirrors ``cleat/cleattest/cleattest.go`` (``EnableReplay``,
``StartReplay``, ``AssertReplayDivergence``) and follows its rules. The full
statement is on :class:`CleatTestHarness`.

Port of the Go pattern from ``durable/durabletest/durabletest.go``.
"""

from __future__ import annotations

import copy
import json
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any, TypeVar

from .host_calls import (
    INFINITE_TIMEOUT_MS,
    ChildResult,
    HostCalls,
    PromiseResult,
    RetryPolicy,
    SignalResult,
    SuspendSentinel,
    _decode_fetch_response,
)

# ---------------------------------------------------------------------------
# Call record for test assertions
# ---------------------------------------------------------------------------


@dataclass
class CallRecord:
    """A single recorded call made through the test harness.

    Attributes
    ----------
    service:
        The service name called (e.g. ``"payment"``).
    operation:
        The operation name called (e.g. ``"charge"``).
    request:
        The request string (JSON for durable calls).
    response:
        The configured stub response string.
    error:
        The configured stub error, or ``None``.
    """

    service: str
    operation: str
    request: str
    response: str = ""
    error: str | None = None


@dataclass
class RecordedCall:
    """One host call captured by :meth:`CleatTestHarness.enable_replay`.

    The name and fields are Go's ``cleattest.RecordedCall``.

    Attributes
    ----------
    function:
        The host-call family (``"DurableCall"``, ``"DurableSleep"``, ...).
    args:
        The matching key: ``function`` plus the call's arguments, joined with
        ``|`` (see :class:`CleatTestHarness`, "Replay").
    response:
        The value the call returned, by reference as a Python object. Go holds
        text here; Python keeps the typed value so that a replayed ``poll_signal``
        still returns a tuple and a replayed ``await_signals_ms`` a
        :class:`SignalResult`.
    error:
        The exception the call raised, or ``None``.
    """

    function: str
    args: str
    response: Any = None
    error: Exception | None = None


_R = TypeVar("_R")


# ---------------------------------------------------------------------------
# Stub types
# ---------------------------------------------------------------------------


@dataclass
class _CallStub:
    """Internal stub record for a call."""

    service: str
    operation: str
    response: str
    error: str | None = None


@dataclass
class _ChildStub:
    """Internal stub record for a child workflow."""

    name: str
    result: str
    error: str | None = None


@dataclass
class _SignalStub:
    """A pending signal waiting to be delivered."""

    name: str
    payload: str
    deliver_at_ms: int


@dataclass
class _PromiseState:
    """State of a promise in the test harness."""

    name: str
    status: str = "pending"  # "pending", "resolved", "rejected"
    result: str = ""
    error: str = ""


# ---------------------------------------------------------------------------
# TestHarness — configurable HostCalls mock
# ---------------------------------------------------------------------------


class CleatTestHarness(HostCalls):
    """Mock HostCalls with configurable stubs for WASM-free testing.

    Records all durable calls, signals, child workflows, and promises.
    Use the ``stub_*`` methods to configure responses before invoking
    workflow code.

    Attributes
    ----------
    now_ms:
        Current simulated time in milliseconds since epoch.
    call_history:
        List of all durable calls made (for test assertions).

    Replay
    ------
    ``enable_replay()`` -> run -> ``start_replay()`` -> run ->
    ``assert_replay_divergence(n)`` is the Python form of Go's
    ``EnableReplay`` / ``StartReplay`` / ``AssertReplayDivergence``
    (``cleat/cleattest/cleattest.go``). Claims below are READ from that file and
    from this one, and pinned by ``tests/test_replay_harness.py``.

    *Recording.* After ``enable_replay()`` every recorded host call appends a
    :class:`RecordedCall` (function, key, result or exception). Errors are
    recorded too, so a call that raised during recording raises the same
    exception during replay.

    *Replay.* After ``start_replay()`` a call whose key was recorded returns the
    recorded result (or raises the recorded exception) WITHOUT running the
    harness body: no stub is consumed, no ``call_history`` row is added, and
    ``sleep_ms`` does not advance ``now_ms``. A call whose key was not recorded
    increments the divergence count and then runs exactly as it does outside
    replay (it consumes its stub, appends its row, raises if no stub exists).

    *The key* is Go's, built from the RAW argument text, **not canonicalised**:
    ``DurableCall|<service>|<operation>|<request>`` where ``<request>`` is what
    ``HostCalls._marshal`` makes of the argument -- a ``str`` unchanged, anything
    else ``json.dumps(value)`` with no ``sort_keys``. So these are different
    keys, and a divergence: dict key order (``{"a": 1, "b": 2}`` vs
    ``{"b": 2, "a": 1}``); ``1`` vs ``1.0``; the string ``'{"a":1}'`` vs the dict
    ``{"a": 1}`` (``{"a": 1}`` has a space); and ``None`` is ``null``. Raw text
    is chosen on purpose: canonicalising would turn a change that is red under
    Go's harness green here. A re-run with the same input builds its dicts in
    the same order, so an unchanged workflow is unaffected. Fields are joined
    with an unescaped ``|`` as in Go, so two different calls can share a key
    (``("a|b", "c")`` and ``("a", "b|c")``).

    *Rules* (all Go's): a record is never consumed, so a call made twice during
    replay hits the one record twice; call order is not checked; when the same
    key is called again with a different stub, the recorded result wins; the
    constant keys (``Now``, ``Random``, ``Version``, ``MinVersion``) replay
    their FIRST record for every later call; a retried call (``call_with_retry``)
    is one key, so every attempt hits the first record.

    *Recorded families (16)*, each under Go's key: ``call`` (``DurableCall``),
    ``plugin_call`` (``PluginCall|<bare plugin name>|<function>|<input>``, Go's
    form, not this harness's ``plugin:<name>`` service), ``sleep_ms``
    (``DurableSleep``), ``await_signals_ms`` (``DurableAwaitSignals``),
    ``poll_signal``, ``poll_cancellation``, ``child_workflow``, ``await_child``,
    ``now``, ``random``, ``version``, ``min_version``, ``defer``
    (``DurableDefer``), ``continue_as_new``, ``send`` (``DurableSend``) and
    ``schedule_invoke`` (``ScheduleInvoke``). Methods that delegate to these are
    recorded through them: ``call_with_retry``, ``call_with_heartbeat``,
    ``fetch`` (as ``DurableCall|http|fetch|...``), ``call_typed``,
    ``fetch_json``, ``fetch_get``, ``fetch_get_json``, ``sleep`` (-> ``sleep_ms``)
    and ``await_all_children`` (-> ``await_child``).

    *Not recorded (5 of Go's 21 families)*: ``continue_as_new_versioned``,
    ``signal_workflow``, ``acquire_lock``, ``release_lock`` and ``side_effect``.
    This harness does not implement them -- the inherited method raises
    ``NotImplementedError`` before any harness state is touched -- so there is
    no result to record. They do not diverge; they raise, as they do without
    replay.

    *Differences from Go.* (1) ``assert_replay_divergence`` refuses outside the
    replay phase (before ``enable_replay()`` and ``start_replay()``): Go's
    assert passes a 0 there, a count that measured nothing. (2) A recorded
    result is kept as a Python object, copied on record and on replay, rather
    than as text. (3) Python's recording is of the harness methods, so the
    ``plugin_call`` and ``fetch`` paths are recorded without any engine.

    ``reset()`` clears the recording, the mode and the divergence count with
    everything else. A child run id embeds ``len(call_history)``
    (``test-child-<name>-<n>``), so a child miss that follows a hit gets a
    different id than the recorded one and a following ``await_child`` is a
    second miss.
    """

    def __init__(self) -> None:
        super().__init__()
        # Simulated clock (starts at 2024-01-01T00:00:00Z)
        self._start_ms: int = 1704067200000
        self.now_ms: int = self._start_ms
        self._version_val: int = 1
        self._min_version_val: int = 1
        self._workflow_id: str = "test-workflow-id"
        self._run_id: str = "test-run-id"

        # Stubs
        self._call_stubs: list[_CallStub] = []
        self._child_stubs: dict[str, _ChildStub] = {}
        self._pending_signals: list[_SignalStub] = []

        # Call history for assertions
        self.call_history: list[CallRecord] = []

        # Promise state
        self._promises: dict[str, _PromiseState] = {}
        self._promise_counter: int = 0

        # Query state store
        self._query_state: dict[str, str] = {}

        # Scope state (virtual object scope)
        self._scope_object_type: str = ""
        self._scope_instance_key: str = ""
        self._scope_prefix: str = ""

        # Replay state (cleat#5322). Mirrors Go's replayMode / replayRecording /
        # replayHistory / replayDivergence.
        self._replay_mode: bool = False
        self._replay_recording: bool = False
        self._replay_history: list[RecordedCall] = []
        self._replay_divergence: int = 0

    # ------------------------------------------------------------------
    # Stub configuration
    # ------------------------------------------------------------------

    def stub_call(
        self,
        service: str,
        operation: str,
        response: str = "",
        error: str | None = None,
    ) -> None:
        """Register a stub response for a ``call``.

        Stubs are consumed in FIFO order. If multiple stubs are registered
        for the same (service, operation), they are used in sequence.

        Parameters
        ----------
        service:
            Service name to match (e.g. ``"payment"``).
        operation:
            Operation name to match (e.g. ``"charge"``).
        response:
            The response string to return (typically JSON).
        error:
            If set, raises a ``RuntimeError`` with this message instead
            of returning the response.
        """
        self._call_stubs.append(
            _CallStub(service=service, operation=operation, response=response, error=error)
        )

    def stub_signal(self, signal_name: str, payload: str) -> None:
        """Queue a pending signal for delivery.

        The signal is available for ``poll_signal`` immediately. For
        ``await_signals``, it is delivered when the simulated clock
        reaches or passes its delivery time.

        Parameters
        ----------
        signal_name:
            The signal name.
        payload:
            The signal payload string.
        """
        self._pending_signals.append(
            _SignalStub(name=signal_name, payload=payload, deliver_at_ms=self.now_ms)
        )

    def stub_promise(self, promise_id: str, value: str) -> None:
        """Resolve a promise with the given value.

        After calling this, ``await_promise`` will immediately return
        the resolved value for the given promise ID.

        Parameters
        ----------
        promise_id:
            The promise ID to resolve.
        value:
            The resolved value string.
        """
        if promise_id in self._promises:
            self._promises[promise_id].status = "resolved"
            self._promises[promise_id].result = value
        else:
            self._promises[promise_id] = _PromiseState(name="stub", status="resolved", result=value)

    def stub_reject_promise(self, promise_id: str, error: str) -> None:
        """Reject a promise with the given error message.

        Parameters
        ----------
        promise_id:
            The promise ID to reject.
        error:
            The error message.
        """
        if promise_id in self._promises:
            self._promises[promise_id].status = "rejected"
            self._promises[promise_id].error = error
        else:
            self._promises[promise_id] = _PromiseState(name="stub", status="rejected", error=error)

    def stub_child_workflow(self, name: str, result: str, error: str | None = None) -> None:
        """Register a stub result for a child workflow.

        Parameters
        ----------
        name:
            Child workflow definition name.
        result:
            The result JSON to return.
        error:
            If set, ``await_child`` will raise a ``RuntimeError``.
        """
        self._child_stubs[name] = _ChildStub(name=name, result=result, error=error)

    def register_child_stub(self, name: str, response: str) -> None:
        """Register a stub for a child workflow with the given name.

        When a child workflow with this name is started, ``child_workflow``
        returns a run ID and the pre-configured response is returned by
        ``await_child``. Supports multiple different child workflow names.

        This is a simpler alternative to ``stub_child_workflow`` (no error
        parameter).

        Parameters
        ----------
        name:
            Child workflow definition name.
        response:
            The response string to return when awaiting the child.
        """
        self._child_stubs[name] = _ChildStub(name=name, result=response, error=None)

    # ------------------------------------------------------------------
    # Clock control
    # ------------------------------------------------------------------

    def advance_time(self, ms: int) -> None:
        """Advance the simulated clock by the given milliseconds.

        Parameters
        ----------
        ms:
            Number of milliseconds to advance.
        """
        self.now_ms += ms

    def set_time(self, epoch_ms: int) -> None:
        """Set the simulated clock to an absolute time.

        Parameters
        ----------
        epoch_ms:
            Milliseconds since Unix epoch.
        """
        self.now_ms = epoch_ms

    def reset(self) -> None:
        """Reset all harness state: stubs, history, clock, promises."""
        self.now_ms = self._start_ms
        self._call_stubs.clear()
        self._child_stubs.clear()
        self._pending_signals.clear()
        self.call_history.clear()
        self._promises.clear()
        self._query_state.clear()
        self._version_val = 1
        self._min_version_val = 1
        self._scope_object_type = ""
        self._scope_instance_key = ""
        self._scope_prefix = ""
        self._replay_mode = False
        self._replay_recording = False
        self._replay_history.clear()
        self._replay_divergence = 0

    # ------------------------------------------------------------------
    # Replay (cleat#5322; see the class docstring)
    # ------------------------------------------------------------------

    def enable_replay(self) -> None:
        """Start recording every host call (Go: ``EnableReplay``).

        Keeps any history already recorded, as Go does.
        """
        self._replay_mode = True
        self._replay_recording = True

    def start_replay(self) -> None:
        """Switch from recording to replay (Go: ``StartReplay``).

        Zeroes the divergence count and keeps the recorded history. Calls made
        from now on return their recorded result; a call with no record counts
        as a divergence.
        """
        self._replay_recording = False
        self._replay_divergence = 0

    def assert_replay_divergence(self, expected: int) -> None:
        """Fail unless exactly *expected* calls had no recorded counterpart.

        Go: ``AssertReplayDivergence``. Unlike Go it refuses outside the replay
        phase, because a 0 asserted there measures nothing.

        Raises
        ------
        AssertionError
            ``CleatTestHarness: expected replay divergence count N, got M`` on a
            mismatch; or a message naming the missing ``enable_replay()`` /
            ``start_replay()`` when no replay has been started.
        """
        if not self._replay_mode:
            raise AssertionError(
                "CleatTestHarness: enable_replay() has not been called, "
                "so no call was recorded or checked"
            )
        if self._replay_recording:
            raise AssertionError(
                "CleatTestHarness: start_replay() has not been called since "
                "enable_replay(), so no call was checked"
            )
        if self._replay_divergence != expected:
            raise AssertionError(
                f"CleatTestHarness: expected replay divergence count {expected}, "
                f"got {self._replay_divergence}"
            )

    def _replayed(self, function: str, key: str, live: Callable[[], _R]) -> _R:
        """Replay or record one host call; run *live* when it is neither a hit
        nor in a replay.

        ``key`` is the full matching key (``function|args``). During replay a
        record with the same function and key answers instead of *live*; none
        counts a divergence and falls through to *live*. During recording the
        outcome of *live* is appended, an ``Exception`` included (a
        ``SuspendSentinel`` is one). A
        ``BaseException`` such as ``KeyboardInterrupt`` propagates unrecorded.
        """
        if self._replay_mode and not self._replay_recording:
            for rec in self._replay_history:
                if rec.function == function and rec.args == key:
                    if rec.error is not None:
                        raise rec.error
                    return copy.copy(rec.response)
            self._replay_divergence += 1
            return live()
        if not (self._replay_mode and self._replay_recording):
            return live()
        try:
            result = live()
        except Exception as exc:
            self._replay_history.append(RecordedCall(function, key, None, exc))
            raise
        self._replay_history.append(RecordedCall(function, key, copy.copy(result), None))
        return result

    # ------------------------------------------------------------------
    # Test assertions
    # ------------------------------------------------------------------

    def call_count(self, service: str, operation: str) -> int:
        """Return how many calls were made to the given service+operation.

        Parameters
        ----------
        service:
            Service name.
        operation:
            Operation name.

        Returns
        -------
        int
            Number of matching calls in the call history.
        """
        return sum(
            1 for r in self.call_history if r.service == service and r.operation == operation
        )

    def _known_bare_plugin_names(self) -> set[str]:
        """Bare plugin names this harness could recognise from a service name.

        THE UNION IS LOAD-BEARING, not belt-and-braces. A call stub is
        CONSUMED when its call is made (``_call_stubs.pop``), so neither source
        alone covers both cases that matter:

          * registered but never called -> only in ``_call_stubs``
          * registered, called, consumed -> only in ``call_history``

        cleat#2567.
        """
        services = {s.service for s in self._call_stubs}
        services |= {r.service for r in self.call_history}
        return {s.removeprefix("plugin:") for s in services if s.startswith("plugin:")}

    def _refuse_unmatchable_service(self, service: str) -> None:
        """Refuse an assertion over a name that cannot match the call it means.

        ``plugin_call`` derives ``service = f"plugin:{plugin_name}"``, so a bare
        plugin name is not an alternative spelling -- it is a name that can never
        match the record the author meant. Left alone it certifies the opposite
        of what it says: an absence assertion over a call that happened still
        returns True, because nothing was ever recorded under that name.

        ONLY PLUGIN SERVICES CAN BE CHECKED THIS WAY, and that is not a
        shortcoming of the guard. For ``call``, ``send`` and ``schedule_invoke``
        the service is CALLER-SUPPLIED, so any string can match, and
        ``assert_not_called("email", "send")`` over a deliberately unstubbed
        ``email`` is a meaningful assertion rather than a vacuous one --
        asserting the workflow did not take a path. Refusing those would demand
        a stub for the thing you are asserting was never called, which is
        backwards. The name is decidable exactly where the harness derives it.
        """
        if service in self._known_bare_plugin_names():
            raise AssertionError(
                f'no stub registered for service "{service}"\n'
                f'plugin services are registered as "plugin:<name>", '
                f'e.g. "plugin:{service}"'
            )

    def assert_called(self, service: str, operation: str) -> bool:
        """Return True if a call to the given service+operation was made.

        Parameters
        ----------
        service:
            Service name.
        operation:
            Operation name.

        Returns
        -------
        bool
            True if the call appears in the history.

        Raises
        ------
        AssertionError
            If ``service`` is the bare form of a plugin service this harness
            knows about, where it can never match. See
            :meth:`_refuse_unmatchable_service`.
        """
        self._refuse_unmatchable_service(service)
        return self.call_count(service, operation) > 0

    def assert_not_called(self, service: str, operation: str) -> bool:
        """Return True if NO call to the given service+operation was made.

        Parameters
        ----------
        service:
            Service name.
        operation:
            Operation name.

        Returns
        -------
        bool
            True if the call does NOT appear in the history.

        Raises
        ------
        AssertionError
            If ``service`` is the bare form of a plugin service this harness
            knows about, where it can never match -- so the ``True`` this would
            otherwise return certifies the opposite of what it says. See
            :meth:`_refuse_unmatchable_service`.
        """
        self._refuse_unmatchable_service(service)
        return self.call_count(service, operation) == 0

    def last_call(self, service: str, operation: str) -> CallRecord | None:
        """Return the last call record for the given service+operation.

        Parameters
        ----------
        service:
            Service name.
        operation:
            Operation name.

        Returns
        -------
        CallRecord or None
            The last matching call record, or None if no match.
        """
        for rec in reversed(self.call_history):
            if rec.service == service and rec.operation == operation:
                return rec
        return None

    # ------------------------------------------------------------------
    # HostCalls method overrides
    # ------------------------------------------------------------------

    def now(self) -> int:
        return self._replayed("Now", "Now", lambda: self.now_ms)

    def random(self) -> int:
        # Deterministic: always return 42 for test predictability
        return self._replayed("Random", "Random", lambda: 42)

    def version(self) -> int:
        return self._replayed("Version", "Version", lambda: self._version_val)

    def min_version(self) -> int:
        return self._replayed("MinVersion", "MinVersion", lambda: self._min_version_val)

    def current_workflow_id(self) -> str:
        return self._workflow_id

    def current_run_id(self) -> str:
        return self._run_id

    def log(self, message: str) -> None:
        # Best-effort: no-op in test harness
        pass

    def set_query_state(self, key: str, value: str) -> None:
        self._query_state[key] = value

    def get_query_state(self, key: str, result_type: type = str) -> Any:
        val = self._query_state.get(key, "")
        if result_type is str:
            return val
        data = json.loads(val)
        if isinstance(data, dict):
            return result_type(**data)
        return result_type(data)

    # ------------------------------------------------------------------
    # call
    # ------------------------------------------------------------------

    def call(
        self, service: str, operation: str, request: Any, timeout_ms: int | None = None
    ) -> str:
        # ``timeout_ms`` is accepted so a workflow that passes it runs under the
        # harness (HostCalls.call takes it, and the harness raised TypeError on it:
        # cleat#3820). It is not enforced: a stubbed call returns at once, so there is
        # no latency for a deadline to cut, and a stub that should fail with a timeout
        # is expressed as a stubbed error.
        req_str = self._marshal(request)
        return self._replayed(
            "DurableCall",
            f"DurableCall|{service}|{operation}|{req_str}",
            lambda: self._call_live(service, operation, req_str),
        )

    def _call_live(self, service: str, operation: str, req_str: str) -> str:
        # Find first matching stub
        for i, stub in enumerate(self._call_stubs):
            if stub.service == service and stub.operation == operation:
                # Consume the stub
                self._call_stubs.pop(i)
                rec = CallRecord(
                    service=service,
                    operation=operation,
                    request=req_str,
                    response=stub.response,
                    error=stub.error,
                )
                self.call_history.append(rec)
                if stub.error:
                    raise RuntimeError(f"call({service}.{operation}) failed: {stub.error}")
                return stub.response

        # No stub found
        rec = CallRecord(
            service=service,
            operation=operation,
            request=req_str,
            response="",
            error="no stub registered",
        )
        self.call_history.append(rec)
        raise RuntimeError(
            f"CleatTestHarness: no stub registered for {service}.{operation} (request: {req_str})"
        )

    def call_with_retry(
        self, service: str, operation: str, request: Any, retry: RetryPolicy
    ) -> str:
        # Delegate to call (simplified; no actual retry in harness)
        return self.call(service, operation, request)

    def call_with_heartbeat(
        self,
        service: str,
        operation: str,
        request: Any,
        heartbeat_interval_ms: int,
    ) -> str:
        # Delegate to call (no heartbeat simulation)
        return self.call(service, operation, request)

    def fetch(
        self,
        url: str,
        method: str = "GET",
        headers: dict | None = None,
        body: str = "",
    ) -> tuple:
        # Delegate to call("http", "fetch", ...)
        request = {"url": url, "method": method, "headers": headers or {}, "body": body}
        return _decode_fetch_response(self.call("http", "fetch", request))

    # ------------------------------------------------------------------
    # sleep
    # ------------------------------------------------------------------

    # ``sleep``, ``await_signals`` and ``await_promise`` are deliberately NOT
    # overridden here. :class:`HostCalls` defines each in SECONDS and delegates to
    # its ``_ms`` form, and the ``_ms`` form is the primitive a host implements.
    # Overriding only the primitive means a workflow's ``h.sleep(5)`` converts to
    # 5000 ms exactly as it does on a worker, and the harness has no second copy
    # of the conversion to get wrong. cleat#3820: the harness used to override the
    # three seconds-named methods with MILLISECOND signatures, so the same
    # ``h.sleep(5)`` that sleeps 5 s on a worker advanced the harness clock 5 ms,
    # and ``sleep_ms`` and the other ``_ms`` forms raised NotImplementedError.
    # tests/test_harness_units_match_hostcalls.py pins the correspondence.

    def sleep_ms(self, timeout_ms: int) -> bool:
        def live() -> bool:
            # In the test harness, sleep advances the clock immediately
            self.now_ms += timeout_ms
            return False

        return self._replayed("DurableSleep", f"DurableSleep|{timeout_ms}", live)

    # ------------------------------------------------------------------
    # Signals
    # ------------------------------------------------------------------

    def poll_signal(self, name: str) -> tuple:
        def live() -> tuple:
            for i, sig in enumerate(self._pending_signals):
                if sig.name == name and sig.deliver_at_ms <= self.now_ms:
                    self._pending_signals.pop(i)
                    return (sig.payload, True)
            return ("", False)

        return self._replayed("PollSignal", f"PollSignal|{name}", live)

    def await_signals_ms(self, signal_names: list[str], timeout_ms: int | None) -> SignalResult:
        if timeout_ms is None:
            timeout_ms = INFINITE_TIMEOUT_MS
        # Go keys on %v of the names slice: "[a b]".
        key = f"DurableAwaitSignals|[{' '.join(signal_names)}]|{timeout_ms}"
        return self._replayed(
            "DurableAwaitSignals",
            key,
            lambda: self._await_signals_live(signal_names, timeout_ms),
        )

    def _await_signals_live(self, signal_names: list[str], timeout_ms: int) -> SignalResult:
        # Check for any immediately available signal
        for i, sig in enumerate(self._pending_signals):
            if sig.name in signal_names and sig.deliver_at_ms <= self.now_ms:
                self._pending_signals.pop(i)
                return SignalResult(name=sig.name, payload=sig.payload, timed_out=False)

        # A timeout of 0 or less is do not wait (cleat#4144): nothing was available, so it timed out at once.
        if timeout_ms <= 0:
            return SignalResult(name="", payload="", timed_out=True)

        # Waiting without a limit is explicit (``None`` or ``INFINITE_TIMEOUT_MS``). Simulate by raising SuspendSentinel
        # (matching real host behavior).
        if timeout_ms >= INFINITE_TIMEOUT_MS:
            raise SuspendSentinel()

        # Advance time to simulate blocking
        self.now_ms += timeout_ms
        # Check again after time advance
        for i, sig in enumerate(self._pending_signals):
            if sig.name in signal_names and sig.deliver_at_ms <= self.now_ms:
                self._pending_signals.pop(i)
                return SignalResult(name=sig.name, payload=sig.payload, timed_out=False)

        return SignalResult(name="", payload="", timed_out=True)

    def poll_cancellation(self) -> tuple:
        return self._replayed("PollCancellation", "PollCancellation", lambda: (False, ""))

    # ------------------------------------------------------------------
    # Child workflows
    # ------------------------------------------------------------------

    def child_workflow(self, name: str, input: Any) -> str:
        input_str = self._marshal(input)
        return self._replayed(
            "ChildWorkflow",
            f"ChildWorkflow|{name}|{input_str}",
            lambda: self._child_workflow_live(name, input_str),
        )

    def _child_workflow_live(self, name: str, input_str: str) -> str:
        stub = self._child_stubs.get(name)
        run_id = f"test-child-{name}-{len(self.call_history)}"

        # Record the child workflow invocation.
        self.call_history.append(
            CallRecord(
                service="workflow",
                operation=name,
                request=input_str,
                response=run_id,
            )
        )

        if stub:
            return run_id

        return run_id

    def await_child(self, run_id: str) -> str:
        return self._replayed(
            "AwaitChild", f"AwaitChild|{run_id}", lambda: self._await_child_live(run_id)
        )

    def _await_child_live(self, run_id: str) -> str:
        # Resolve by finding the matching stub
        for child_name, stub in self._child_stubs.items():
            if run_id.startswith(f"test-child-{child_name}"):
                if stub.error:
                    raise RuntimeError(stub.error)
                return stub.result
        return '{"status": "completed"}'

    def await_all_children(self, run_ids: list[str]) -> list[ChildResult]:
        results = []
        for run_id in run_ids:
            try:
                result = self.await_child(run_id)
                results.append(ChildResult(run_id=run_id, result=result, error=None))
            except RuntimeError as e:
                results.append(ChildResult(run_id=run_id, result="", error=str(e)))
        return results

    # ------------------------------------------------------------------
    # State
    # ------------------------------------------------------------------

    # ------------------------------------------------------------------
    # Promises
    # ------------------------------------------------------------------

    def create_promise(self, name: str, ttl_ms: int | None = None) -> str:
        self._promise_counter += 1
        promise_id = f"test-prom-{name}-{self._promise_counter}"
        if name in self._promises:
            self._promises[promise_id] = self._promises.pop(name)
            self._promises[promise_id].name = name
        else:
            self._promises[promise_id] = _PromiseState(name=name)
        return promise_id

    def await_promise_ms(self, promise_id: str, timeout_ms: int | None) -> PromiseResult:
        if timeout_ms is None:
            timeout_ms = INFINITE_TIMEOUT_MS
        ps = self._promises.get(promise_id)
        if ps is None:
            raise RuntimeError(f"promise {promise_id} not found")

        if ps.status == "resolved":
            return PromiseResult(result=ps.result, timed_out=False, rejected=False)
        if ps.status == "rejected":
            return PromiseResult(result=ps.error, timed_out=False, rejected=True)

        # Pending — simulate timeout. A wait without a limit does not advance the clock by the sentinel.
        if 0 < timeout_ms < INFINITE_TIMEOUT_MS:
            self.now_ms += timeout_ms
        return PromiseResult(result="", timed_out=True, rejected=False)

    def resolve_promise(self, promise_id: str, value: str) -> None:
        if promise_id in self._promises:
            self._promises[promise_id].status = "resolved"
            self._promises[promise_id].result = value

    def reject_promise(self, promise_id: str, error: str) -> None:
        if promise_id in self._promises:
            self._promises[promise_id].status = "rejected"
            self._promises[promise_id].error = error

    # ------------------------------------------------------------------
    # Defer, continue_as_new, send, schedule, plugin
    # ------------------------------------------------------------------

    def defer(self, description: str) -> str:
        return self._replayed(
            "DurableDefer",
            f"DurableDefer|{description}",
            lambda: f"test-defer-{len(self.call_history)}",
        )

    def continue_as_new(self, input: Any) -> None:
        self._replayed("ContinueAsNew", f"ContinueAsNew|{self._marshal(input)}", lambda: None)

    def extend_timeout(self, additional_ms: int) -> None:
        """Extend the workflow's execution timeout (no-op in test harness)."""

    # ------------------------------------------------------------------
    # Scope management (virtual object lifecycle)
    # ------------------------------------------------------------------

    def set_scope(self, object_type: str, instance_key: str) -> str:
        """Set the current virtual object scope.

        Returns the previous scope prefix (empty string if none was set).
        """
        prev = self._scope_prefix
        self._scope_object_type = object_type
        self._scope_instance_key = instance_key
        self._scope_prefix = (
            f"vo:{object_type}:{instance_key}:" if object_type and instance_key else ""
        )
        return prev

    def get_scope(self) -> tuple[str, str]:
        """Return the current virtual object scope.

        Returns ``(object_type, instance_key)`` or ``("", "")`` if no
        scope is active.
        """
        return (self._scope_object_type, self._scope_instance_key)

    def clear_scope(self) -> str:
        """Remove the current scope and return the previous scope prefix."""
        prev = self._scope_prefix
        self._scope_object_type = ""
        self._scope_instance_key = ""
        self._scope_prefix = ""
        return prev

    def uuid(self, seed: str) -> str:
        """Generate a deterministic UUID from a seed."""
        # Return a hash-based deterministic UUID for testing
        return f"test-uuid-{seed}"

    def send(self, service: str, operation: str, request: Any) -> None:
        req_str = self._marshal(request)

        def live() -> None:
            self.call_history.append(
                CallRecord(service=service, operation=operation, request=req_str)
            )

        self._replayed("DurableSend", f"DurableSend|{service}|{operation}|{req_str}", live)

    def schedule_invoke(self, service: str, operation: str, request: Any, delay_ms: int) -> None:
        req_str = self._marshal(request)

        def live() -> None:
            self.call_history.append(
                CallRecord(
                    service=service,
                    operation=operation,
                    request=json.dumps({"body": req_str, "delay_ms": delay_ms}),
                )
            )

        self._replayed(
            "ScheduleInvoke",
            f"ScheduleInvoke|{service}|{operation}|{req_str}|{delay_ms}",
            live,
        )

    def plugin_call(self, plugin_name: str, function_name: str, input: Any) -> str:
        # Plugin calls are recorded under the namespaced service name the
        # base class dispatches on -- `host_calls.py` calls
        # `_call_or_raise(f"plugin:{plugin_name}", ...)` -- which is also
        # the name a stub is registered under via `stub_call`.  Recording
        # the bare plugin name here would make `call_history` disagree
        # with both.  See cleat#2547.
        req_str = self._marshal(input)
        # The replay key is Go's: the BARE plugin name (cleattest.go:1862), not
        # the "plugin:<name>" service the stub and call_history use.
        return self._replayed(
            "PluginCall",
            f"PluginCall|{plugin_name}|{function_name}|{req_str}",
            lambda: self._plugin_call_live(plugin_name, function_name, req_str),
        )

    def _plugin_call_live(self, plugin_name: str, function_name: str, req_str: str) -> str:
        service = f"plugin:{plugin_name}"

        # Check for stubs — try matching registered stubs
        for i, stub in enumerate(self._call_stubs):
            if stub.service == service and stub.operation == function_name:
                self._call_stubs.pop(i)
                self.call_history.append(
                    CallRecord(
                        service=service,
                        operation=function_name,
                        request=req_str,
                        response=stub.response,
                        error=stub.error,
                    )
                )
                if stub.error:
                    raise RuntimeError(stub.error)
                return stub.response

        self.call_history.append(
            CallRecord(
                service=service,
                operation=function_name,
                request=req_str,
                response="",
                error="no stub registered",
            )
        )
        raise RuntimeError(
            f"CleatTestHarness: no stub registered for plugin {plugin_name}.{function_name}"
        )
