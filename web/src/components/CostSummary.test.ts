import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/svelte';
import CostSummary from './CostSummary.svelte';
import { extractCostFromEvents } from '../lib/cost';
import type { EventRecord } from '../lib/types';
import realRun from '../lib/fixtures/llm-plugin-call.history.json';

// The dashboard's cost summary is fed by extractCostFromEvents (pages/Dashboard.svelte).
describe('CostSummary with plugin_call history', () => {
  it('S1: shows the model row and total for a real plugin-call run', () => {
    const breakdown = extractCostFromEvents(realRun as EventRecord[]);
    const { container } = render(CostSummary, { breakdown });
    expect(screen.queryByText(/No LLM usage found/)).toBeNull();
    expect(container.textContent).toContain('agent-stub-1');
    expect(container.textContent).toContain('$0.0042');
    expect(container.textContent).toContain('300');
  });
});
