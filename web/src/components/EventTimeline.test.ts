import { describe, it, expect } from 'vitest';
import { render } from '@testing-library/svelte';
import EventTimeline from './EventTimeline.svelte';
import type { EventRecord } from '../lib/types';
import realRun from '../lib/fixtures/llm-plugin-call.history.json';
import plantedRedacted from '../lib/fixtures/plugin-call-planted.redacted.json';

// cleat#3892: a call through plugins/llm is a `plugin_call` record. The timeline
// used to print its type twice and nothing else. `events` is also a
// testing-library option name, so the props go under `props`.
//
// realRun is the /history body of a real run (ai-agent-platform against its
// model stub). plantedRedacted is what /history SERVES for planted secrets; the
// Go test TestTheHistoryAPIRedactsAnLLMPluginCall pins it to the API.
function show(events: EventRecord[]) {
  return render(EventTimeline, { props: { events } });
}

function items(container: HTMLElement) {
  return Array.from(container.querySelectorAll<HTMLElement>('.timeline-item'));
}

function expandAll(container: HTMLElement) {
  container.querySelectorAll('details').forEach((d) => (d.open = true));
}

describe('EventTimeline plugin_call rows', () => {
  it('T1: labels a real llm.chat step and keeps its payloads collapsed', () => {
    const { container } = show(realRun as EventRecord[]);
    const rows = items(container);
    expect(rows.length).toBe(4);
    expect(rows[0].querySelector('.event-detail')!.textContent).toBe('llm.chat');
    expect(rows[1].querySelector('.event-detail')!.textContent).toBe('blobstore.put');
    // collapsed: <details> present, none open, and Input/Output both offered
    const details = Array.from(rows[0].querySelectorAll('details'));
    expect(details.map((d) => d.querySelector('summary')!.textContent)).toEqual(['Input', 'Output']);
    expect(details.every((d) => !d.open)).toBe(true);
  });

  it('T2: expanding Output shows the recorded plugin_output verbatim', () => {
    const { container } = show(realRun as EventRecord[]);
    const first = items(container)[0];
    const out = first.querySelectorAll('details')[1].querySelector('pre')!;
    expect(out.textContent).toBe((realRun as EventRecord[])[0].plugin_output);
    const inp = first.querySelectorAll('details')[0].querySelector('pre')!;
    expect(inp.textContent).toBe((realRun as EventRecord[])[0].plugin_input);
  });

  it('T3: shows plugin_error and marks only that row as an error', () => {
    const events: EventRecord[] = [
      { step: 0, type: 'plugin_call', plugin_name: 'llm', plugin_func: 'chat', plugin_input: '{}', plugin_output: '{"ok":1}' },
      { step: 1, type: 'plugin_call', plugin_name: 'llm', plugin_func: 'chat', plugin_input: '{}', plugin_error: 'provider said no' },
    ];
    const rows = items(show(events).container);
    expect(rows[1].textContent).toContain('Error: provider said no');
    expect(rows[1].classList.contains('type-error')).toBe(true);
    // the sibling has no error of its own, so the other row's error does not colour it
    expect(rows[0].textContent).not.toContain('Error:');
    expect(rows[0].classList.contains('type-error')).toBe(false);
  });

  it('T4: a failed call with no output renders the label and the error, and offers no Output', () => {
    const { container } = show([
      { step: 2, type: 'plugin_call', plugin_name: 'llm', plugin_func: 'chat', plugin_error: 'egress refused' },
    ]);
    const row = items(container)[0];
    expect(row.querySelector('.event-detail')!.textContent).toBe('llm.chat');
    expect(row.textContent).toContain('egress refused');
    expect(row.querySelectorAll('details').length).toBe(0);
  });

  it('T4b: a plugin_call with no name or func keeps the plain type as its label', () => {
    const row = items(show([{ step: 0, type: 'plugin_call' }]).container)[0];
    expect(row.querySelector('.event-detail')!.textContent).toBe('plugin_call');
  });

  it('T5: markup in a payload is text, in both fields', () => {
    const hostile = '<img src=x onerror="window.__pwned=1"><script>window.__pwned=1</script>';
    const { container } = show([
      { step: 0, type: 'plugin_call', plugin_name: 'x', plugin_func: 'y', plugin_input: hostile, plugin_output: hostile },
    ]);
    expandAll(container);
    const [input, output] = Array.from(container.querySelectorAll('details'));
    for (const d of [input, output]) {
      expect(d.querySelector('img')).toBeNull();
      expect(d.querySelector('script')).toBeNull();
      expect(d.textContent).toContain(hostile);
    }
    expect((window as any).__pwned).toBeUndefined();
  });
});

// The planted values the Go test feeds the API (cmd/cleat-worker/
// the_history_api_redacts_an_llm_plugin_call_test.go). Both are exact values
// .gitleaks.toml allowlists.
const PLANTED = ['sk-live-SECRET123', 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c2VyMTIzIn0.a1b2c3d4e5f6g7h8i9j0'];

function renderedPayloads(events: EventRecord[]): string {
  const { container } = show(events);
  expandAll(container);
  return container.textContent ?? '';
}

describe('EventTimeline redaction (cleat#3584)', () => {
  it('T6: the planted secrets are absent from a step rendered from what the API serves', () => {
    const text = renderedPayloads(plantedRedacted as EventRecord[]);
    for (const secret of PLANTED) expect(text).not.toContain(secret);
    expect(text).toContain('[REDACTED]');
    // and the step is really on screen, so the absence above is not an empty render
    expect(text).toContain('llm.chat');
    expect(text).toContain('gpt-4o-mini');
  });

  it('T7: KNOWN-POSITIVE: the same check finds the secrets when the records are not redacted', () => {
    // The two planted values put back where the API served [REDACTED].
    const unredacted = (plantedRedacted as EventRecord[]).map((r) => ({
      ...r,
      plugin_input: r.plugin_input?.replace('[REDACTED]', PLANTED[1]).replace('[REDACTED]', PLANTED[0]),
      plugin_error: r.plugin_error ? PLANTED[1] : r.plugin_error,
    }));
    const text = renderedPayloads(unredacted);
    for (const secret of PLANTED) expect(text).toContain(secret);
  });
});
