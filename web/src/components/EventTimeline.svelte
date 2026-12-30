<script lang="ts">
  import type { EventRecord } from '../lib/types';

  let { events }: { events: EventRecord[] } = $props();

  function itemClass(ev: EventRecord) {
    const type = ev.type;
    if (type === 'sleep') return 'type-sleep';
    if (type === 'await_signals' || type === 'signal_received') return 'type-signal';
    if (type === 'call' && events.some(e => e.err)) return 'type-error';
    // A plugin call is flagged for its OWN error only.
    if (type === 'plugin_call' && ev.plugin_error) return 'type-error';
    return '';
  }

  function eventLabel(ev: EventRecord): string {
    switch (ev.type) {
      case 'call': return ev.service ? `${ev.service}.${ev.op}` : 'call';
      case 'plugin_call': return ev.plugin_name && ev.plugin_func ? `${ev.plugin_name}.${ev.plugin_func}` : 'plugin_call';
      case 'sleep': return `Sleep ${ev.duration_ms}ms`;
      case 'await_signals': return `Await: ${ev.signal_names}`;
      case 'signal_received': return `Signal: ${ev.signal_name}`;
      case 'defer': return `Defer: ${ev.defer_description}`;
      case 'child_workflow': return `Child: ${ev.child_name}`;
      case 'await_child': return `Await child: ${ev.run_id}`;
      case 'continue_as_new': return 'Continue as New';
      default: return ev.type;
    }
  }
</script>

<div class="timeline">
  {#each events as ev (ev.step)}
    <div class="timeline-item {itemClass(ev)}">
      <div class="event-type">{ev.type}</div>
      <div class="event-detail">{eventLabel(ev)}</div>
      {#if ev.request}
        <div class="event-meta">Request: {ev.request.slice(0, 100)}{ev.request.length > 100 ? '...' : ''}</div>
      {/if}
      {#if ev.response}
        <div class="event-meta">Response: {ev.response.slice(0, 100)}{ev.response.length > 100 ? '...' : ''}</div>
      {/if}
      {#if ev.err}
        <div class="event-meta" style="color: var(--color-danger)">Error: {ev.err}</div>
      {/if}
      <!-- A plugin call's payloads can be a whole prompt and completion, so they stay collapsed. The
           API redacts them before they get here (cleat#3584); they are text-interpolated, never {@html}. -->
      {#if ev.plugin_input}
        <details class="plugin-io"><summary>Input</summary><pre>{ev.plugin_input}</pre></details>
      {/if}
      {#if ev.plugin_output}
        <details class="plugin-io"><summary>Output</summary><pre>{ev.plugin_output}</pre></details>
      {/if}
      {#if ev.plugin_error}
        <div class="event-meta" style="color: var(--color-danger)">Error: {ev.plugin_error}</div>
      {/if}
    </div>
  {/each}
  {#if events.length === 0}
    <p style="color: var(--color-text-muted); font-size: 0.85rem;">No events recorded.</p>
  {/if}
</div>

<style>
  .plugin-io { margin-top: 0.25rem; font-size: 0.8rem; }
  .plugin-io summary { cursor: pointer; color: var(--color-text-muted); }
  .plugin-io pre {
    max-height: 20rem;
    overflow: auto;
    white-space: pre-wrap;
    word-break: break-word;
    margin: 0.25rem 0 0;
  }
</style>
