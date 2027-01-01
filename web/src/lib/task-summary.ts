import type { ModelTokenStat, Task } from "./types";

type Coverage = { enabled: boolean; scope_rows: number; tested: number; denominator: number };

// This is a read-only snapshot. A terminal task status cannot establish what
// fraction was reviewed or why a person marked a task done.
export function taskSummary(task: Task, coverage: Coverage | null) {
  const known =
    task.coverage_enabled !== false &&
    coverage?.enabled &&
    coverage.scope_rows > 0 &&
    Number.isSafeInteger(coverage.denominator) &&
    coverage.denominator > 0 &&
    Number.isSafeInteger(coverage.tested) &&
    coverage.tested >= 0 &&
    coverage.tested <= coverage.denominator;
  const reasons = { done: "not_recorded", failed: "failure", timeout: "time_limit", paused: "paused" } as const;
  return {
    task_id: task.id,
    status: task.status,
    stop_reason: Object.hasOwn(reasons, task.status) ? reasons[task.status as keyof typeof reasons] : null,
    coverage: known
      ? {
          reviewed: coverage.tested,
          total: coverage.denominator,
          state: coverage.tested === coverage.denominator ? ("complete" as const) : ("partial" as const),
        }
      : { reviewed: null, total: null, state: "unknown" as const },
  };
}

// Keep the optional read independent from the three-second task polls.
// A status change invalidates both the fraction and any pending response.
export function coveragePoll<T>(
  fetchCoverage: (id: string, signal: AbortSignal) => Promise<T>,
  publish: (value: T | null) => void,
) {
  let active: AbortController | undefined;
  let current = "";
  function cancel() {
    active?.abort();
    active = undefined;
  }
  function reset() {
    cancel();
    current = "";
    publish(null);
  }
  async function refresh(task: Task) {
    const key = JSON.stringify([task.id, task.status, task.completed_at, task.coverage_enabled]);
    if (current !== key) {
      reset();
      current = key;
    }
    if (active || task.coverage_enabled === false) return;
    const controller = new AbortController();
    active = controller;
    const timeout = setTimeout(() => {
      if (active === controller) reset();
    }, 15000);
    try {
      const result = await fetchCoverage(task.id, controller.signal);
      if (active === controller) publish(result);
    } catch {
      if (active === controller) publish(null);
    } finally {
      clearTimeout(timeout);
      if (active === controller) active = undefined;
    }
  }
  return { refresh, reset, cancel };
}

export function usageTotals(models: ModelTokenStat[]) {
  return models.reduce(
    (sum, model) => ({
      calls: sum.calls + model.calls,
      input: sum.input + model.input_tokens,
      output: sum.output + model.output_tokens,
      cacheRead: sum.cacheRead + model.cache_read_tokens,
      cacheWrite: sum.cacheWrite + model.cache_write_tokens,
      reasoning: sum.reasoning + (model.reasoning_tokens ?? 0),
    }),
    { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, reasoning: 0, calls: 0 },
  );
}
