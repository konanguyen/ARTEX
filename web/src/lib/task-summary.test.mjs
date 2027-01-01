import assert from "node:assert/strict";
import test from "node:test";

import { coveragePoll, taskSummary, usageTotals } from "./task-summary.ts";

const task = { id: "93", status: "done", description: "private", goal: "private", goals_total: 1, goals_met: 1 };
const partial = { enabled: true, scope_rows: 1, denominator: 167, tested: 22 };

test("status and recorded coverage are independent and the download contains no task text", () => {
  assert.deepEqual(taskSummary(task, partial), {
    task_id: "93", status: "done", stop_reason: "not_recorded",
    coverage: { reviewed: 22, total: 167, state: "partial" },
  });
  for (const [status, reason] of [["paused", "paused"], ["failed", "failure"], ["timeout", "time_limit"], ["running", null], ["queued", null]]) {
    const value = taskSummary({ ...task, status }, { ...partial, tested: 167 });
    assert.equal(value.stop_reason, reason);
    assert.equal(value.coverage.state, "complete");
  }
  assert.equal(taskSummary(task, { ...partial, tested: 0 }).coverage.reviewed, 0);
  assert.equal(taskSummary(task, { ...partial, denominator: 1000, tested: 999 }).coverage.state, "partial");
});

test("missing, disabled, empty and inconsistent coverage remains unknown", () => {
  for (const data of [null, ...[{enabled:false}, {scope_rows:0}, {tested:168}, {tested:-1}, {tested:1.5}, {denominator:0}, {denominator:null}].map(change=>({...partial,...change}))]) {
    assert.deepEqual(taskSummary(task, data).coverage, { reviewed: null, total: null, state: "unknown" });
  }
  assert.equal(taskSummary({...task, coverage_enabled:false}, partial).coverage.state, "unknown");
});

test("a cache write without reuse is counted once, even across models", () => {
  const oneTurn = {model:"a", calls:1, input_tokens:80, cache_write_tokens:65, cache_read_tokens:0, output_tokens:12};
  assert.deepEqual(usageTotals([oneTurn]), {calls:1,input:80,cacheWrite:65,cacheRead:0,output:12,reasoning:0});
  assert.deepEqual(usageTotals([oneTurn, {model:"b",calls:1,input_tokens:100,cache_read_tokens:90,cache_write_tokens:5,output_tokens:9,reasoning_tokens:7}]),
    {calls:2,input:180,cacheWrite:70,cacheRead:90,output:21,reasoning:7});
});

test("coverage cannot pair a new status with a stale or out-of-order fraction", async () => {
  const requests = [];
  let display;
  const load = coveragePoll((id, signal) => new Promise((resolve, reject) => {
    requests.push({ id, signal, resolve, reject });
  }), value => { display = value; });
  const running = {...task, status:"running"};
  const first = load.refresh(running);
  requests[0].resolve({ ...partial, tested: 1, denominator: 1 });
  await first;
  assert.equal(display.tested, 1);
  const old = load.refresh(running);
  await load.refresh(running);
  assert.equal(requests.length, 2, "do not pile up requests");
  const latest = load.refresh(task);
  assert.equal(requests[1].signal.aborted, true);
  assert.equal(display, null);
  requests[2].resolve(partial);
  await latest;
  requests[1].resolve({tested:1,denominator:1});
  await old;
  assert.equal(display, partial);
  const failed = load.refresh(task);
  requests[3].reject(new Error("temporarily unavailable"));
  await failed;
  assert.equal(display, null);
  const cancelled = load.refresh(task);
  load.cancel();
  requests[4].resolve(partial);
  await cancelled;
  assert.equal(display, null);
});
