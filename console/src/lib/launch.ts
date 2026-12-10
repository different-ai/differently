// The launcher's model: how a batch is planned and sent, and what the
// server's preview says about it. Nothing here touches the DOM.
import { commonCurrency } from './pricing.ts';
import type { CandidateEvaluation, PlacementDecision, SandboxPreview } from '@differently/sdk';

/** Guards against a slip of the hand; the server's quotas and budgets are the real limits. */
export const MAX_PER_POOL = 50;
export const MAX_TOTAL = 100;

/** A count field's value as a whole number from 0 to max. */
export function clampCount(v: unknown, max = MAX_PER_POOL): number {
  const n = Math.floor(Number(v));
  return Number.isFinite(n) && n > 0 ? Math.min(n, max) : 0;
}

/** One entry per sandbox to create. Pools are interleaved so they fill at the same pace. */
export function planOf(counts: Record<string, number>): string[] {
  const left = Object.entries(counts)
    .map(([pool, n]) => ({ pool, n: clampCount(n) }))
    .filter((x) => x.n > 0);
  const plan: string[] = [];
  while (left.some((x) => x.n > 0)) {
    for (const x of left) {
      if (x.n > 0) {
        plan.push(x.pool);
        x.n--;
      }
    }
  }
  return plan;
}

/** What happened to one create request. */
export interface Outcome {
  pool: string;
  id?: string;
  error?: string;
}

export interface Summary {
  requested: number;
  created: number;
  refused: number;
  pools: { pool: string; created: number; refused: number; reasons: string[] }[];
}

/** Outcomes grouped by pool, with each distinct refusal reason once. */
export function summarize(outcomes: Outcome[]): Summary {
  const s: Summary = { requested: outcomes.length, created: 0, refused: 0, pools: [] };
  for (const o of outcomes) {
    let row = s.pools.find((p) => p.pool === o.pool);
    if (!row) s.pools.push((row = { pool: o.pool, created: 0, refused: 0, reasons: [] }));
    if (o.error === undefined) {
      row.created++;
      s.created++;
    } else {
      row.refused++;
      s.refused++;
      if (!row.reasons.includes(o.error)) row.reasons.push(o.error);
    }
  }
  return s;
}

/** Runs tasks with at most `limit` in flight. Results keep the tasks' order; onEach reports progress. */
export async function runLimited<T>(tasks: (() => Promise<T>)[], limit: number, onEach?: (done: number) => void): Promise<T[]> {
  const results = new Array<T>(tasks.length);
  let next = 0;
  let done = 0;
  const worker = async () => {
    while (next < tasks.length) {
      const i = next++;
      results[i] = await tasks[i]();
      onEach?.(++done);
    }
  };
  await Promise.all(Array.from({ length: Math.max(1, Math.min(limit, tasks.length)) }, worker));
  return results;
}

// ---- the launch wizard: what the server's preview says about a plan ----

export type Step = 'what' | 'where' | 'review' | 'launch';
export const STEPS: { id: Step; label: string }[] = [
  { id: 'what', label: 'What' },
  { id: 'where', label: 'Where' },
  { id: 'review', label: 'Review' },
  { id: 'launch', label: 'Launch' },
];

/** One pool as a place to pin sandboxes, from the server's evaluation of it. */
export interface PoolChoice {
  pool: string;
  trust: string;
  /** Placement would accept a sandbox pinned here. It may still wait for room. */
  open: boolean;
  /** It could start one now. */
  ready: boolean;
  /** Placement's order when nothing is pinned; 0 when unranked. */
  rank: number;
  /** Estimated cost of one sandbox of this request, per hour. */
  hourly: number;
  currency?: string;
  note: string;
}

const OVERFLOW = 'held for overflow';

function noteOf(c: CandidateEvaluation): string {
  const reasons = c.reasons ?? [];
  if (!c.eligible) return reasons.join('; ') || 'not eligible';
  if (!c.hasCapacity) return `waits: ${reasons.join('; ') || 'no room now'}`;
  if (c.rank === 1) return "placement's first choice";
  if (reasons.some((r) => r.startsWith(OVERFLOW))) return 'takes pinned work; otherwise kept for overflow';
  return c.rank ? `ranked ${c.rank}` : 'can take work';
}

/** One row per pool the decision evaluated, places that can start work first. */
export function choicesOf(d: PlacementDecision | undefined): PoolChoice[] {
  const rows = (d?.candidates ?? []).map((c) => ({
    pool: c.pool,
    trust: c.trust,
    open: c.eligible,
    ready: c.eligible && c.hasCapacity,
    rank: c.rank ?? 0,
    hourly: c.estimatedCostPerHour ?? 0,
    currency: c.costCurrency,
    note: noteOf(c),
  }));
  const order = (r: PoolChoice) => (r.ready ? 0 : r.open ? 1 : 2);
  return rows.sort((a, b) => order(a) - order(b) || (a.rank || 1e9) - (b.rank || 1e9) || a.pool.localeCompare(b.pool));
}

/** Either placement chooses for `count` sandboxes, or each is pinned to a pool. */
export type Plan = { mode: 'auto'; count: number } | { mode: 'pinned'; counts: Record<string, number> };

/** How many sandboxes a plan asks for. */
export function sizeOf(plan: Plan): number {
  if (plan.mode === 'auto') return clampCount(plan.count, MAX_TOTAL);
  return Object.values(plan.counts).reduce((n, v) => n + clampCount(v), 0);
}

/** The pools a pinned plan uses, with their counts, in a stable order. */
export function poolsOf(plan: Plan): [string, number][] {
  if (plan.mode === 'auto') return [];
  return Object.entries(plan.counts)
    .map(([pool, n]) => [pool, clampCount(n)] as [string, number])
    .filter(([, n]) => n > 0)
    .sort(([a], [b]) => a.localeCompare(b));
}

/** What one preview says about one part of the plan. */
export interface ReviewRow {
  /** The pinned pool, or '' when placement chooses. */
  pool: string;
  /** Where placement would put the first one. */
  placedOn: string;
  count: number;
  accepted: number;
  startNow: number;
  hourly: number;
  currency?: string;
  waits: string;
  refusal: string;
  outcome: string;
}

export function reviewRow(pool: string, count: number, p: SandboxPreview): ReviewRow {
  const d = p.decision;
  const where = pool || d?.pool || '';
  const candidates = d?.candidates ?? [];
  const cand = candidates.find(c => c.pool === where);
  const currency = !pool && count > 1
    ? commonCurrency(candidates.filter(c => c.eligible).map(c => c.costCurrency))
    : cand?.costCurrency;
  return {
    pool,
    placedOn: d?.outcome === 'placed' ? (d.pool ?? '') : '',
    count,
    accepted: p.accepted,
    startNow: p.startNow,
    hourly: cand?.estimatedCostPerHour ?? 0,
    currency,
    waits: p.waits ?? '',
    refusal: p.refusal?.message ?? '',
    outcome: d?.outcome ?? '',
  };
}

export interface Totals {
  count: number;
  accepted: number;
  startNow: number;
  /** Estimated cost per hour of what starts now. */
  hourlyNow: number;
  /** Estimated cost per hour once every accepted sandbox runs. */
  hourlyAll: number;
  currency?: string;
}

export function totalsOf(rows: ReviewRow[]): Totals {
  const currency = commonCurrency(rows.filter(r => r.accepted > 0).map(r => r.currency));
  const t: Totals = { currency, count: 0, accepted: 0, startNow: 0, hourlyNow: 0, hourlyAll: 0 };
  for (const r of rows) {
    t.count += r.count;
    t.accepted += r.accepted;
    t.startNow += r.startNow;
    t.hourlyNow += r.startNow * r.hourly;
    t.hourlyAll += r.accepted * r.hourly;
  }
  return t;
}

/**
 * The tenant-wide limit a pinned plan meets. Each pool's preview is judged
 * against today's queue alone, so a queue limit shared by the whole plan
 * shows only in a preview of the whole batch.
 */
export function sharedLimit(whole: SandboxPreview | undefined, count: number): string {
  if (!whole || whole.accepted >= count || whole.refusal?.code !== 'quota_exceeded') return '';
  return `Only ${whole.accepted} of ${count} would be accepted: ${whole.refusal.message}`;
}

/**
 * Totals for a pinned plan once the preview of the whole batch is counted:
 * a queue limit shared by every pool caps what all of them accept together.
 */
export function capTotals(t: Totals, whole: SandboxPreview | undefined): Totals {
  if (!whole || whole.accepted >= t.accepted) return t;
  const accepted = whole.accepted;
  const share = t.accepted ? accepted / t.accepted : 0;
  return { ...t, accepted, startNow: Math.min(t.startNow, accepted), hourlyNow: t.hourlyNow * Math.min(1, share), hourlyAll: t.hourlyAll * share };
}

/** One line that says what launching would do. */
export function verdictOf(t: Totals): { tone: 'ok' | 'warn' | 'bad'; text: string } {
  if (t.count === 0) return { tone: 'bad', text: 'Nothing to launch' };
  if (t.accepted === 0) return { tone: 'bad', text: 'None of these would be accepted' };
  const n = (k: number) => `${k} sandbox${k === 1 ? '' : 'es'}`;
  if (t.accepted < t.count) return { tone: 'warn', text: `${t.accepted} of ${t.count} would be accepted; ${t.startNow} could start now` };
  if (t.startNow < t.accepted) return { tone: 'warn', text: `All ${n(t.count)} would be accepted; ${t.startNow} could start now and the rest queue` };
  return { tone: 'ok', text: `All ${n(t.count)} would be accepted and could start now` };
}
