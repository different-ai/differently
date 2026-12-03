// The launch wizard's model, checked without a browser.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { capTotals, choicesOf, poolsOf, reviewRow, sharedLimit, sizeOf, totalsOf, verdictOf } from '../src/lib/launch.ts';

const decision = (candidates: unknown[], over: Record<string, unknown> = {}) =>
  ({ strategy: 'private-first', external: 'overflow', outcome: 'placed', pool: 'fc', reason: '', policies: [], evaluatedAt: '', candidates, ...over }) as never;

const preview = (over: Record<string, unknown>) =>
  ({ count: 1, accepted: 1, startNow: 1, resolved: {}, decision: decision([{ pool: 'fc', trust: 'private', eligible: true, hasCapacity: true, estimatedCostPerHour: 0.04, rank: 1 }]), ...over }) as never;

test('pools are listed as places to pin work, with the server reasons', () => {
  const rows = choicesOf(decision([
    { pool: 'shut', trust: 'external', eligible: false, hasCapacity: false, estimatedCostPerHour: 0, reasons: ['external pool not approved by policy'] },
    { pool: 'burst', trust: 'external', eligible: true, hasCapacity: true, estimatedCostPerHour: 0.02, reasons: ['held for overflow: a private pool can take this now'] },
    { pool: 'full', trust: 'private', eligible: true, hasCapacity: false, estimatedCostPerHour: 0.01, reasons: ['at concurrency limit 2'] },
    { pool: 'fc', trust: 'private', eligible: true, hasCapacity: true, estimatedCostPerHour: 0.04, rank: 1 },
  ]));
  assert.deepEqual(rows.map((r) => [r.pool, r.open, r.ready, r.note]), [
    ['fc', true, true, "placement's first choice"],
    ['burst', true, true, 'takes pinned work; otherwise kept for overflow'],
    ['full', true, false, 'waits: at concurrency limit 2'],
    ['shut', false, false, 'external pool not approved by policy'],
  ]);
  assert.deepEqual(choicesOf(undefined), []);
});

test('a plan counts what it asks for, within the limits', () => {
  assert.equal(sizeOf({ mode: 'auto', count: 3 }), 3);
  assert.equal(sizeOf({ mode: 'auto', count: 1000 }), 100);
  assert.equal(sizeOf({ mode: 'pinned', counts: { a: 2, b: -1, c: 3 } }), 5);
  assert.deepEqual(poolsOf({ mode: 'pinned', counts: { b: 1, a: 2, c: 0 } }), [['a', 2], ['b', 1]]);
  assert.deepEqual(poolsOf({ mode: 'auto', count: 4 }), []);
});

test('the review adds up what each preview said', () => {
  const auto = reviewRow('', 4, preview({ count: 4, accepted: 4, startNow: 3, waits: 'project active sandbox limit 3 reached' }));
  assert.deepEqual([auto.placedOn, auto.hourly, auto.outcome], ['fc', 0.04, 'placed']);
  const refused = reviewRow('burst', 2, preview({ count: 2, accepted: 0, startNow: 0, refusal: { code: 'no_eligible_pool', message: 'no pool satisfies placement policy for this sandbox' }, decision: decision([], { outcome: 'rejected', pool: undefined }) }));
  assert.deepEqual([refused.placedOn, refused.refusal, refused.hourly], ['', 'no pool satisfies placement policy for this sandbox', 0]);
  const t = totalsOf([auto, refused]);
  assert.deepEqual([t.count, t.accepted, t.startNow], [6, 4, 3]);
  assert.ok(Math.abs(t.hourlyNow - 0.12) < 1e-9 && Math.abs(t.hourlyAll - 0.16) < 1e-9);
  assert.deepEqual(verdictOf(t), { tone: 'warn', text: '4 of 6 would be accepted; 3 could start now' });
  assert.equal(verdictOf(totalsOf([auto])).text, 'All 4 sandboxes would be accepted; 3 could start now and the rest queue');
  assert.equal(verdictOf(totalsOf([reviewRow('', 1, preview({}))])).tone, 'ok');
  assert.equal(verdictOf(totalsOf([refused])).tone, 'bad');
});

test('a queue limit shared by the whole plan is reported once', () => {
  const whole = preview({ count: 8, accepted: 5, refusal: { code: 'quota_exceeded', message: 'project queue limit 5 reached' } });
  assert.equal(sharedLimit(whole, 8), 'Only 5 of 8 would be accepted: project queue limit 5 reached');
  assert.equal(sharedLimit(preview({ count: 8, accepted: 8 }), 8), '');
  // A placement refusal is shown on each pool's row, not as a shared limit.
  assert.equal(sharedLimit(preview({ accepted: 0, refusal: { code: 'no_eligible_pool', message: 'x' } }), 3), '');
  assert.equal(sharedLimit(undefined, 3), '');
});

test('the whole batch caps what the pools accept together', () => {
  const rows = [reviewRow('a', 2, preview({ count: 2, accepted: 2, startNow: 0 })), reviewRow('b', 2, preview({ count: 2, accepted: 2, startNow: 0 }))];
  const t = capTotals(totalsOf(rows), preview({ count: 4, accepted: 3, startNow: 0 }));
  assert.deepEqual([t.count, t.accepted, t.startNow], [4, 3, 0]);
  assert.equal(verdictOf(t).text, '3 of 4 would be accepted; 0 could start now');
  const same = totalsOf(rows);
  assert.equal(capTotals(same, undefined), same);
  assert.equal(capTotals(same, preview({ count: 4, accepted: 4 })), same);
});

test('a launch aggregate needs one known currency across all accepted previews', () => {
  const base = reviewRow('', 1, preview({}));
  const row = { ...base, currency: 'EUR' };
  assert.equal(totalsOf([row, row]).currency, 'EUR');
  assert.equal(totalsOf([row, { ...row, currency: 'USD' }]).currency, undefined);
  assert.equal(totalsOf([row, { ...row, currency: undefined }]).currency, undefined);
});
