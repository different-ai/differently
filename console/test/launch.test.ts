// The sandbox launcher's model, checked without a browser.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { clampCount, planOf, runLimited, summarize } from '../src/lib/launch.ts';

test('counts are whole numbers within the limit, and the plan interleaves pools', () => {
  assert.deepEqual([clampCount('7'), clampCount(-3), clampCount('x'), clampCount(2.9), clampCount(999)], [7, 0, 0, 2, 50]);
  const counts = { freestyle: 2, daytona: 4, off: 0, x: 1 };
  assert.deepEqual(planOf(counts), ['freestyle', 'daytona', 'x', 'freestyle', 'daytona', 'daytona', 'daytona']);
  assert.deepEqual(planOf({}), []);
});

test('outcomes are grouped by pool with each refusal reason once', () => {
  const s = summarize([
    { pool: 'daytona', id: 'sbx_1' }, { pool: 'daytona', id: 'sbx_2' },
    { pool: 'freestyle', error: 'quota exceeded' }, { pool: 'freestyle', error: 'quota exceeded' }, { pool: 'freestyle', id: 'sbx_3' },
  ]);
  assert.deepEqual([s.requested, s.created, s.refused], [5, 3, 2]);
  assert.deepEqual(s.pools, [
    { pool: 'daytona', created: 2, refused: 0, reasons: [] },
    { pool: 'freestyle', created: 1, refused: 2, reasons: ['quota exceeded'] },
  ]);
});

test('requests run a few at a time and keep their order', async () => {
  let inFlight = 0;
  let peak = 0;
  const seen: number[] = [];
  const tasks = Array.from({ length: 9 }, (_, i) => async () => {
    peak = Math.max(peak, ++inFlight);
    await new Promise((r) => setTimeout(r, 5 - (i % 3)));
    inFlight--;
    return i * 2;
  });
  const out = await runLimited(tasks, 3, (done) => seen.push(done));
  assert.deepEqual(out, [0, 2, 4, 6, 8, 10, 12, 14, 16]);
  assert.equal(peak, 3);
  assert.deepEqual(seen, [1, 2, 3, 4, 5, 6, 7, 8, 9]);
  assert.deepEqual(await runLimited([], 3), []);
});
