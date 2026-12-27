import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/svelte';
import CostPanel from './CostPanel.svelte';
import type { EventRecord } from '../lib/types';
import realRun from '../lib/fixtures/llm-plugin-call.history.json';

// cleat#3892: a call through plugins/llm is a plugin_call, and the panel used to
// answer "No LLM calls detected" for a run made entirely of them.
// `events` is also a testing-library option name, so the props go under `props`.
describe('CostPanel with plugin_call history', () => {
  it('P1: shows the llm.chat calls of a real run, not "No LLM calls detected"', () => {
    const { container } = render(CostPanel, { props: { events: realRun as EventRecord[], workflowName: 'ai-agent-platform' } });
    expect(screen.queryByText(/No LLM calls detected/)).toBeNull();

    const metrics = Array.from(container.querySelectorAll('.cost-metric')).map((m) => ({
      label: m.querySelector('.cost-label')!.textContent!.trim(),
      value: m.querySelector('.cost-value')!.textContent!.trim(),
    }));
    expect(metrics.find((m) => m.label === 'LLM Calls')!.value).toBe('2');
    expect(metrics.find((m) => m.label === 'Total Tokens')!.value).toBe('300');
    // $0.0042 recorded (formatCost prints 5 decimals below a cent), and the model is not in the provider's price table, so it is an estimate
    expect(metrics.find((m) => m.label === 'Total Cost')!.value).toBe('≈$0.00420');
    expect(container.querySelectorAll('tbody tr').length).toBe(2);
    expect(container.textContent).toContain('agent-stub-1');
  });

  it('P1b: an exact (not estimated) price carries no ≈', () => {
    const exact: EventRecord = {
      step: 0,
      type: 'plugin_call',
      plugin_name: 'llm',
      plugin_func: 'chat',
      plugin_output: JSON.stringify({
        usage: { prompt_tokens: 100, completion_tokens: 50, total_tokens: 150 },
        cost: 0.5,
        model: 'gpt-4o',
      }),
    };
    const { container } = render(CostPanel, { props: { events: [exact] } });
    expect(container.textContent).not.toContain('≈');
    expect(container.textContent).toContain('$0.5000');
  });

  it('keeps the empty message for a history with no llm call', () => {
    render(CostPanel, { props: { events: [{ step: 0, type: 'sleep', duration_ms: 5 }] } });
    expect(screen.getByText(/No LLM calls detected/)).toBeTruthy();
  });
});
