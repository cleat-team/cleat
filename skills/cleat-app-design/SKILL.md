---
name: cleat-app-design
description: Decision rules, patterns, anti-patterns and a checklist for designing an application on cleat durable workflows, each linking the cleat app-design guide.
---

# Designing an application on cleat

**cleat version:** 0.8.0

Guide (source of truth): https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md

In a cleat checkout: [the guide](../../docs/how-to/design-an-application-on-cleat.md)

This skill holds no fact the guide does not. Where it and the guide differ, the guide is right.

## Decision rules

- One run per business object that people act on over time; the application's tables own what crosses objects: [guide, section 1](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#1-one-run-per-business-object-or-per-step)
- Read lists with their state in the same request, and page by cursor: [guide, lists](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#lists)
- Read your own write with a minimum state version, not a polling barrier: [guide, detail reads](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#detail-reads-and-query-state)
- READ: The change feed is PostgreSQL only and off until a database administrator switches it on; keep a design that works with it off and apply changes by `change_seq` when on: [guide, change feed](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#the-change-feed-postgresql-and-off-by-default)
- An update when the caller needs an answer, a signal for a one-way nudge: [guide, updates versus signals](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#updates-versus-signals)
- Keep generated fields out of a start input that has an idempotency key: [guide, start idempotency](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#start-idempotency-what-is-compared)
- A deadline is a durable wait with a timeout; do not loop on waits short enough for the worker to hold in memory, and choose a wait length on purpose: [guide, section 4](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#4-time)
- READ: An update handler returns JSON and takes a request id; distinguish admission refusal (`workflow_terminal`) from an accepted request stranded when the run ends (`update_stranded`): [guide, section 5](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#5-failure)
- Upgrading open runs has no documented tested pattern yet, and continue-as-new is not a fit for a run people act on: [guide, section 6](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#6-upgrading-open-runs)

## Patterns

- One run per order with a published status, a claim update, a withdraw signal and a deadline that escalates: [guide, section 1](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#1-one-run-per-business-object-or-per-step) and [guide, section 4](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#4-time)
- A handler that checks, then mutates, then answers with JSON: [guide, section 5](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#5-failure)
- Test a timeout by advancing the clock, and a recorded run by replaying it: [guide, section 4](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#4-time) and [guide, section 5](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#5-failure)
- READ: Read an update's answer from its promise with `wait`: [guide, waiting for an update's result](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#waiting-for-an-updates-result)

## Anti-patterns

Each has a cost and a source in the guide's table: [guide, section 7](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#7-anti-patterns)

- A call for each item of a list instead of asking for state with the list
- A polling barrier after a write instead of a minimum state version
- Reading a list right after a start and expecting the run
- Ordering by the application's own clock instead of the creation time
- Generated fields in a start input that has an idempotency key
- Designing as if every wait is held
- A plain-text update result
- A projection table for every list, with its cost UNMEASURED

## Checklist

- [ ] Is each run one business object, with the application's tables owning what crosses objects? [section 1](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#1-one-run-per-business-object-or-per-step)
- [ ] Does each list ask for state with the list? [lists](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#lists)
- [ ] Does a read after a write carry a minimum state version? [detail reads](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#detail-reads-and-query-state)
- [ ] READ: Does the design still work with the feed off (PostgreSQL only, off by default)? [change feed](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#the-change-feed-postgresql-and-off-by-default)
- [ ] Does every human action that needs an answer go through an update with a request id? [updates](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#updates-versus-signals)
- [ ] Is the start input free of fields generated per call? [start idempotency](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#start-idempotency-what-is-compared)
- [ ] Is no deadline a loop of waits short enough to be held in memory, and is each wait length chosen on purpose? [time](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#4-time)
- [ ] Does the run keep its history under `--max-quota-events`, since the automatic continue-as-new loses the claim and breaks the stored id? [history](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#1-one-run-per-business-object-or-per-step)
- [ ] Does every update handler return JSON? [failure](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#5-failure)
- [ ] Is a replay deterministic, and is a kill tested? [failure](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#5-failure)
- [ ] Is every cost you quote taken from a source, or written UNMEASURED? [anti-patterns](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#7-anti-patterns)

## Starter templates

- [Go](templates/go/main.go.tmpl), [Python](templates/python/workflow.py), [how to build them](templates/README.md)
- Go, Python and TypeScript are tier 1 ([tiers.yaml](https://github.com/cleat-team/cleat/blob/develop/tiers.yaml)); only Go and Python have a template here. The other SDKs are tier 2 and have none: [guide, section 8](https://github.com/cleat-team/cleat/blob/develop/docs/how-to/design-an-application-on-cleat.md#8-using-the-agent-skill)
