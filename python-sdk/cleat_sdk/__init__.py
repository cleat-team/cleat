"""
cleat-sdk: Python SDK for the Cleat cleat execution framework.

Provides the HostCalls class for making cleat API calls from WASM workflows,
the @cleat_entry decorator for marking workflow entry points, and memory
helpers for the Cleat ABI.

Quick start:
    from cleat_sdk import HostCalls, cleat_entry

    @cleat_entry("my_workflow")
    def my_workflow(h: HostCalls, name: str) -> str:
        h.log(f"Hello, {name}!")
        resp = h.call("my-service", "DoThing", {"name": name})
        return resp
"""

# Puts the modules that a call imports on first use into every component (cleat#4266). It must stay imported from here: componentize-py builds by
# importing the workflow's module, and every workflow imports this package.
from . import _stdlib_preload  # noqa: F401
from .agent import AGENT_WORKFLOW_NAME, AgentConfig, Tool, run_agent
from .client import CleatAPIError, CleatClient, ListPage, QueryResult, StartResult, UpdateRejected
from .entry import cleat_entry, virtual_object
from .host_calls import (
    INFINITE_TIMEOUT_MS,
    ChildResult,
    ChildWorkflowOptions,
    CleatCallError,
    CleatCallPermanentError,
    CleatCallTimeoutError,
    CleatCallTransientError,
    HostCalls,
    PromiseResult,
    RetryPolicy,
    SignalResult,
    SuspendSentinel,
)
from .json_text import JsonText, json_text, raw_json
from .langchain.callbacks import CleatCallbackHandler
from .langgraph.checkpoint import CleatCheckpointer
from .local_host import LocalHostCalls
from .plugins import (
    AuditRecordEventResult,
    AwaitEventResult,
    AwaitWebhookResult,
    BlobGetResult,
    BlobPutResult,
    EvaluateFlagResult,
    EventstoreAppendResult,
    EventstoreReadEntry,
    EventstoreReadResult,
    KvstoreDeleteResult,
    KvstoreGetResult,
    KvstoreListEntry,
    KvstoreListResult,
    KvstorePutResult,
    LLMChatResult,
    LLMEmbedResult,
    LLMListModelsResult,
    PgVectorDeleteResult,
    PgVectorSearchResult,
    PgVectorUpsertBatchResult,
    PgVectorUpsertResult,
    Plugins,
    ProduceResult,
    ResolveIncidentResult,
    SendMessageResult,
    SendWebhookResult,
    StreamEvent,
    TriggerIncidentResult,
)
from .test_harness import CallRecord, CleatTestHarness
from .types import ChildWorkflow, CleatDefer, Saga, SagaStep, SagaStepResult, TerminalError

__all__ = [
    "AGENT_WORKFLOW_NAME",
    "INFINITE_TIMEOUT_MS",
    "AgentConfig",
    "AuditRecordEventResult",
    "AwaitEventResult",
    "AwaitWebhookResult",
    "BlobGetResult",
    "BlobPutResult",
    "CallRecord",
    "ChildResult",
    "ChildWorkflow",
    "ChildWorkflowOptions",
    "CleatAPIError",
    "CleatCallError",
    "CleatCallPermanentError",
    "CleatCallTimeoutError",
    "CleatCallTransientError",
    "CleatCallbackHandler",
    "CleatCheckpointer",
    "CleatClient",
    "CleatDefer",
    "CleatTestHarness",
    "EvaluateFlagResult",
    "EventstoreAppendResult",
    "EventstoreReadEntry",
    "EventstoreReadResult",
    "HostCalls",
    "JsonText",
    "KvstoreDeleteResult",
    "KvstoreGetResult",
    "KvstoreListEntry",
    "KvstoreListResult",
    "KvstorePutResult",
    "LLMChatResult",
    "LLMEmbedResult",
    "LLMListModelsResult",
    "ListPage",
    "LocalHostCalls",
    "PgVectorDeleteResult",
    "PgVectorSearchResult",
    "PgVectorUpsertBatchResult",
    "PgVectorUpsertResult",
    "Plugins",
    "ProduceResult",
    "PromiseResult",
    "QueryResult",
    "ResolveIncidentResult",
    "RetryPolicy",
    "Saga",
    "SagaStep",
    "SagaStepResult",
    "SendMessageResult",
    "SendWebhookResult",
    "SignalResult",
    "StartResult",
    "StreamEvent",
    "SuspendSentinel",
    "TerminalError",
    "Tool",
    "TriggerIncidentResult",
    "UpdateRejected",
    "cleat_entry",
    "json_text",
    "raw_json",
    "run_agent",
    "virtual_object",
]
