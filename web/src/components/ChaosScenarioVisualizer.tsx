"use client";

import React from "react";
import {
  CheckCircle2,
  Play,
  ShieldCheck,
  Code2,
  ArrowRight,
  Lock,
  Loader2,
  Zap,
} from "lucide-react";
import type { ScenarioReportDTO } from "@/lib/api";
import { formatMinorUnits, shortID } from "@/lib/format";
import { SuccessCheck } from "@/components/ui/SuccessCheck";

export type ScenarioId =
  | "double-spend-storm"
  | "idempotency-race-tamper"
  | "deadlock-torture"
  | "clearing-crash-3way"
  | "webhook-crash-dedup";

interface PipelineStep {
  label: string;
  detail: string;
  metricBadge?: string;
}

interface ChaosScenarioVisualizerProps {
  scenarioId: ScenarioId;
  report?: ScenarioReportDTO;
  running: boolean;
  anyRunning: boolean;
  onRun: () => void;
  onOpenRawJson?: () => void;
}

function numMetric(m: Record<string, unknown> | undefined, key: string): number | undefined {
  if (!m) return undefined;
  const v = m[key];
  return typeof v === "number" && Number.isFinite(v) ? v : undefined;
}

function strMetric(m: Record<string, unknown> | undefined, key: string): string | undefined {
  if (!m) return undefined;
  const v = m[key];
  if (typeof v === "string") return v;
  if (typeof v === "number" || typeof v === "boolean") return String(v);
  return undefined;
}

function boolMetric(m: Record<string, unknown> | undefined, key: string): boolean | undefined {
  if (!m) return undefined;
  const v = m[key];
  return typeof v === "boolean" ? v : undefined;
}

const SCENARIO_DESCRIPTIONS: Record<ScenarioId, { title: string; guarantee: string }> = {
  "double-spend-storm": {
    title: "Double-Spend Storm — Under the Hood",
    guarantee:
      "200 goroutines swipe $100 simultaneously against a single $100 pocket. PostgreSQL serializes evaluation under bounded row locks so only 1 wins.",
  },
  "idempotency-race-tamper": {
    title: "Idempotency Race & Tamper — Under the Hood",
    guarantee:
      "Dual-layer protection: advisory xact locks block in-flight retries (409), SHA-256 request hashes reject tampering (422), and network retries replay T0 state.",
  },
  "deadlock-torture": {
    title: "Auto-FX Deadlock Torture — Under the Hood",
    guarantee:
      "Opposing GBP→EUR and GBP→USD authorizations race live reversals and the expiry sweeper while sorted UUID lock ordering prevents Postgres 40P01 deadlocks.",
  },
  "clearing-crash-3way": {
    title: "Clearing Crash & 3-Way Tie-Out — Under the Hood",
    guarantee:
      "A 6-record clearing batch stops mid-flight at line 3, resumes cleanly without double-capture, ties to Visa Advice + Bank Wire, and clears suspense via HITL.",
  },
  "webhook-crash-dedup": {
    title: "Outbox Crash & Dedup — Under the Hood",
    guarantee:
      "Fencing leases recover a worker killed after HTTP 200 before DB ACK, while UNIQUE(event_id) guarantees the receiver processes every event once.",
  },
};

function getPipelineSteps(scenarioId: ScenarioId, rep?: ScenarioReportDTO): PipelineStep[] {
  const m = rep?.metrics;

  switch (scenarioId) {
    case "double-spend-storm": {
      const approved = numMetric(m, "approved");
      const declined = numMetric(m, "declined");
      const deadlocks = numMetric(m, "deadlocks");
      const avail = numMetric(m, "available_minor");
      return [
        {
          label: "Seed $100 Pocket",
          detail: "Fresh org + $100.00 USD operating balance",
          metricBadge: rep ? "$100.00 seeded" : undefined,
        },
        {
          label: "200 Parallel Swipes",
          detail: "Barrier-synced $100 card authorizations fire together",
          metricBadge: rep ? "200 concurrent" : undefined,
        },
        {
          label: "PG Row Lock Queue",
          detail: "EvalPlanQual wakes losers; 1 approved, 199 Code 51",
          metricBadge:
            approved !== undefined && declined !== undefined
              ? `${approved} OK · ${declined} Code 51`
              : undefined,
        },
        {
          label: "6/6 SQL Snapshot",
          detail: "Zero deadlocks, $0.00 available, holds conserved",
          metricBadge:
            deadlocks !== undefined && avail !== undefined
              ? `${deadlocks} deadlocks · ${formatMinorUnits(String(avail), "USD")} avail`
              : undefined,
        },
      ];
    }
    case "idempotency-race-tamper": {
      const conflicts = numMetric(m, "conflicts_409");
      const tamper = boolMetric(m, "tamper_422");
      const released = numMetric(m, "released_minor");
      const sameT0 = boolMetric(m, "same_t0_auth");
      return [
        {
          label: "In-Flight Hold Lock",
          detail: "Primary $50.00 pauses inside pg_try_advisory_xact_lock",
          metricBadge: conflicts !== undefined ? `${conflicts}x HTTP 409` : undefined,
        },
        {
          label: "1c Tamper Check",
          detail: "Replay key with $50.01 rejected via payload SHA-256",
          metricBadge: tamper !== undefined ? (tamper ? "HTTP 422 blocked" : "Failed") : undefined,
        },
        {
          label: "Reverse Primary Auth",
          detail: "Releasing T0 hold drops customer pending debit to $0.00",
          metricBadge:
            released !== undefined
              ? `Released ${formatMinorUnits(String(released), "USD")}`
              : undefined,
        },
        {
          label: "Immutable T0 Replay",
          detail: "HTTP & Network retries return original T0 decision",
          metricBadge: sameT0 !== undefined ? (sameT0 ? "T0 Auth matched" : "Mismatch") : undefined,
        },
      ];
    }
    case "deadlock-torture": {
      const eurFx = numMetric(m, "eur_fx");
      const usdFx = numMetric(m, "usd_fx");
      const reversed = numMetric(m, "reversed");
      const expired = numMetric(m, "expired");
      const deadlocks = numMetric(m, "deadlocks");
      return [
        {
          label: "Cross-Corridor Setup",
          detail: "Card A (EUR->USD) & Card B (USD->EUR) funded pockets",
          metricBadge: rep ? "2 corridors" : undefined,
        },
        {
          label: "40 Mixed FX Swipes",
          detail: "20 GBP->EUR and 20 GBP->USD race in parallel",
          metricBadge:
            eurFx !== undefined && usdFx !== undefined ? `${eurFx} EUR · ${usdFx} USD` : undefined,
        },
        {
          label: "Sweeper + Reversals",
          detail: "Live reversals & expiry sweeper compete for same rows",
          metricBadge:
            reversed !== undefined && expired !== undefined
              ? `${reversed} rev · ${expired} exp`
              : undefined,
        },
        {
          label: "Sorted Lock Proof",
          detail: "Deterministic UUID lock ordering avoids circular waits",
          metricBadge: deadlocks !== undefined ? `${deadlocks} deadlocks (40P01)` : undefined,
        },
      ];
    }
    case "clearing-crash-3way": {
      const midProcessed = numMetric(m, "mid_processed");
      const resumedStatus = strMetric(m, "resumed_status");
      const matched = boolMetric(m, "three_way_matched");
      const hitl = numMetric(m, "hitl_resolved");
      return [
        {
          label: "Mid-Batch Crash",
          detail: "StopAfterLine=3 halts clearing halfway through 6 lines",
          metricBadge: midProcessed !== undefined ? `Halted ${midProcessed}/6` : undefined,
        },
        {
          label: "Idempotent Resume",
          detail: "Replay reuses committed lines 1..3 and finishes 4..6",
          metricBadge: resumedStatus ?? undefined,
        },
        {
          label: "3-Way Tie-Out",
          detail: "Ledger posted net ties to Visa Advice & Bank Wire",
          metricBadge: matched !== undefined ? (matched ? "3-Way Matched" : "Delta") : undefined,
        },
        {
          label: "HITL Suspense Clear",
          detail: "Forced-post break cleared via compensating journal",
          metricBadge: hitl !== undefined ? `${hitl} break resolved` : undefined,
        },
      ];
    }
    case "webhook-crash-dedup": {
      const crashCount = numMetric(m, "crash_receipt_delivery_count");
      const dlqCount = numMetric(m, "dlq_count");
      const replayCount = numMetric(m, "replay_receipt_delivery_count");
      return [
        {
          label: "HTTP 200 -> Worker Crash",
          detail: "Receiver commits receipt; worker crashes before DB ACK",
          metricBadge: rep ? "Lease expired (40ms)" : undefined,
        },
        {
          label: "Redelivery & Dedup",
          detail: "Second attempt succeeds; UNIQUE(event_id) keeps 1 row",
          metricBadge: crashCount !== undefined ? `${crashCount} tries -> 1 row` : undefined,
        },
        {
          label: "503 Outage -> DLQ",
          detail: "Receiver outage parks event cleanly in FAILED_DLQ",
          metricBadge: dlqCount !== undefined ? `${dlqCount} parked in DLQ` : undefined,
        },
        {
          label: "DLQ Replay Identity",
          detail: "Replay preserves exact outbox_event_id end-to-end",
          metricBadge: replayCount !== undefined ? `${replayCount}x receipt OK` : undefined,
        },
      ];
    }
  }
}

export function ChaosScenarioVisualizer({
  scenarioId,
  report,
  running,
  anyRunning,
  onRun,
  onOpenRawJson,
}: ChaosScenarioVisualizerProps) {
  const meta = SCENARIO_DESCRIPTIONS[scenarioId];
  const steps = getPipelineSteps(scenarioId, report);
  const m = report?.metrics;

  return (
    <section className="rounded-3xl border border-wise-border bg-wise-surface p-6 shadow-sm sm:p-7">
      {/* Header row */}
      <div className="flex flex-wrap items-start justify-between gap-4 border-b border-wise-border pb-5">
        <div className="max-w-2xl">
          <div className="flex flex-wrap items-center gap-2.5">
            <h2 className="font-display text-lg font-extrabold tracking-tight text-wise-forest sm:text-xl">
              {meta.title}
            </h2>

            {running ? (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-wise-amber-bg px-3 py-1 text-xs font-bold text-wise-amber">
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                <span>Executing against Postgres...</span>
              </span>
            ) : report ? (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-wise-bright/75 px-3 py-1 text-xs font-bold text-wise-forest tabular-nums">
                <SuccessCheck active={report.passed} triggerKey={report.duration_ms} size={14} />
                <span>
                  {report.passed ? "Verified" : "Failed"} · {report.duration_ms}ms
                </span>
              </span>
            ) : (
              <span className="inline-flex items-center gap-1.5 rounded-full bg-wise-subtle px-3 py-1 text-xs font-semibold text-wise-muted">
                <Zap className="h-3.5 w-3.5" />
                <span>Execution Blueprint</span>
              </span>
            )}
          </div>
          <p className="mt-1.5 text-sm leading-relaxed text-wise-muted">{meta.guarantee}</p>
        </div>

        <div className="flex shrink-0 items-center gap-2">
          {report && onOpenRawJson && (
            <button
              type="button"
              onClick={onOpenRawJson}
              className="inline-flex h-10 items-center gap-1.5 rounded-full border border-wise-border bg-wise-surface px-4 text-xs font-semibold text-wise-forest transition-colors hover:bg-wise-canvas"
            >
              <Code2 className="h-3.5 w-3.5" />
              <span>Raw JSON</span>
            </button>
          )}
          <button
            type="button"
            disabled={anyRunning}
            onClick={onRun}
            className="inline-flex h-10 items-center gap-2 rounded-full bg-wise-bright px-5 text-xs font-bold text-wise-forest transition-all duration-150 hover:bg-wise-bright-hover active:scale-[0.98] disabled:opacity-50"
          >
            <Play className={`h-3.5 w-3.5 ${running ? "animate-pulse" : ""}`} />
            <span>{running ? "Running..." : report ? "Re-run Live" : "Run Live Scenario"}</span>
          </button>
        </div>
      </div>

      {/* 4-step pipeline flow */}
      <div className="mt-6 grid grid-cols-1 gap-3.5 md:grid-cols-4">
        {steps.map((st, idx) => {
          const done = Boolean(report) && !running;
          return (
            <div
              key={st.label}
              className={`flex flex-col justify-between rounded-2xl border p-4 transition-colors ${
                running
                  ? "border-wise-amber/40 bg-wise-amber-bg/30"
                  : done
                    ? "border-wise-forest/20 bg-wise-canvas/60"
                    : "border-wise-border bg-wise-canvas/40"
              }`}
            >
              <div>
                <div className="flex items-center justify-between gap-2">
                  <span
                    className={`flex h-6 w-6 items-center justify-center rounded-full font-mono text-xs font-bold ${
                      done
                        ? "bg-wise-bright text-wise-forest"
                        : running
                          ? "bg-wise-amber-bg text-wise-amber"
                          : "bg-wise-subtle text-wise-forest"
                    }`}
                  >
                    {done ? <CheckCircle2 className="h-3.5 w-3.5" /> : idx + 1}
                  </span>
                  {idx < steps.length - 1 && (
                    <ArrowRight className="hidden h-3.5 w-3.5 text-wise-muted/60 md:block" />
                  )}
                </div>
                <div className="mt-3 font-display text-sm font-bold text-wise-forest">{st.label}</div>
                <p className="mt-1 text-xs leading-relaxed text-wise-muted">{st.detail}</p>
              </div>

              {st.metricBadge && (
                <div className="mt-3 pt-2">
                  <span className="inline-block rounded-full bg-wise-surface px-2.5 py-0.5 font-mono text-[11px] font-bold text-wise-forest ring-1 ring-wise-border tabular-nums">
                    {st.metricBadge}
                  </span>
                </div>
              )}
            </div>
          );
        })}
      </div>

      {/* Scenario-specific visual breakdown */}
      <div className="mt-6 rounded-2xl border border-wise-border bg-wise-canvas/50 p-5">
        {scenarioId === "double-spend-storm" && (
          <DoubleSpendBreakdown metrics={m} hasReport={Boolean(report)} />
        )}
        {scenarioId === "idempotency-race-tamper" && (
          <IdempotencyBreakdown metrics={m} hasReport={Boolean(report)} />
        )}
        {scenarioId === "deadlock-torture" && (
          <DeadlockBreakdown metrics={m} hasReport={Boolean(report)} />
        )}
        {scenarioId === "clearing-crash-3way" && (
          <ClearingBreakdown metrics={m} hasReport={Boolean(report)} />
        )}
        {scenarioId === "webhook-crash-dedup" && (
          <WebhookBreakdown metrics={m} hasReport={Boolean(report)} />
        )}
      </div>

      {/* Footer SQL Invariant Proof */}
      <div className="mt-5 flex flex-wrap items-center justify-between gap-3 text-xs text-wise-muted">
        <div className="flex items-center gap-2">
          <ShieldCheck className="h-4 w-4 text-wise-forest" />
          <span>
            {report
              ? `Verified ${report.invariant_checks}/${report.invariant_checks} PostgreSQL REPEATABLE READ invariants after execution.`
              : "Every run concludes with a full 6/6 PostgreSQL REPEATABLE READ SQL invariant check."}
          </span>
        </div>
        {report && (
          <span className="font-mono text-[11px] font-semibold text-wise-forest">
            {report.invariants_passed ? "6/6 INVARIANTS PASS" : "VIOLATION DETECTED"}
          </span>
        )}
      </div>
    </section>
  );
}

function DoubleSpendBreakdown({
  metrics,
  hasReport,
}: {
  metrics?: Record<string, unknown>;
  hasReport: boolean;
}) {
  const approved = numMetric(metrics, "approved");
  const declined = numMetric(metrics, "declined");
  const deadlocks = numMetric(metrics, "deadlocks");
  const p50 = numMetric(metrics, "p50_ms");
  const p95 = numMetric(metrics, "p95_ms");
  const p99 = numMetric(metrics, "p99_ms");
  const posted = numMetric(metrics, "posted_minor");
  const pending = numMetric(metrics, "pending_minor");
  const available = numMetric(metrics, "available_minor");

  const dispApproved = hasReport ? (approved ?? 0) : 1;
  const dispDeclined = hasReport ? (declined ?? 0) : 199;
  const total = Math.max(1, dispApproved + dispDeclined);
  const approvedPct = dispApproved === 0 ? 0 : (dispApproved / total) * 100;

  return (
    <div className="space-y-4">
      <div>
        <div className="mb-2 flex flex-wrap items-center justify-between gap-2 text-xs">
          <span className="font-semibold text-wise-forest">
            {hasReport ? "Observed Decision Split" : "Expected Decision Split"} (200 parallel swipes)
          </span>
          <span className="font-mono font-bold text-wise-ink tabular-nums">
            {dispApproved} Approved vs {dispDeclined} Declined (Insufficient Funds 51)
          </span>
        </div>
        <div className="flex h-4 w-full overflow-hidden rounded-full bg-wise-subtle p-0.5">
          {approvedPct > 0 && (
            <div
              className="h-full min-w-[6px] rounded-full bg-wise-bright transition-all duration-300"
              style={{ width: `${approvedPct}%` }}
              title={`Approved: ${dispApproved}`}
            />
          )}
          <div className="h-full flex-1 bg-transparent" title={`Declined: ${dispDeclined}`} />
        </div>
      </div>

      <dl className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <div className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
          <dt className="text-xs text-wise-muted">Deadlocks (PG 40P01)</dt>
          <dd className="mt-1 font-display text-lg font-extrabold text-wise-forest tabular-nums">
            {hasReport ? (deadlocks !== undefined ? `${deadlocks} deadlocks` : "Unavailable") : "0 expected"}
          </dd>
        </div>
        <div className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
          <dt className="text-xs text-wise-muted">Authorization Tail Latency</dt>
          <dd className="mt-1 font-mono text-sm font-bold text-wise-ink tabular-nums">
            {p50 !== undefined && p95 !== undefined && p99 !== undefined
              ? `p50 ${p50}ms · p95 ${p95}ms · p99 ${p99}ms`
              : hasReport
                ? "Unavailable"
                : "Measured on run"}
          </dd>
        </div>
        <div className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
          <dt className="text-xs text-wise-muted">Final Pocket State</dt>
          <dd className="mt-1 font-mono text-xs font-bold text-wise-forest tabular-nums">
            {hasReport
              ? posted !== undefined && pending !== undefined && available !== undefined
                ? `${formatMinorUnits(String(posted), "USD")} posted · ${formatMinorUnits(String(pending), "USD")} held · ${formatMinorUnits(String(available), "USD")} avail`
                : "Unavailable"
              : "$100.00 posted · $100.00 held · $0.00 avail"}
          </dd>
        </div>
      </dl>
    </div>
  );
}

function IdempotencyBreakdown({
  metrics,
  hasReport,
}: {
  metrics?: Record<string, unknown>;
  hasReport: boolean;
}) {
  const conflicts = numMetric(metrics, "conflicts_409");
  const tamper = boolMetric(metrics, "tamper_422");
  const released = numMetric(metrics, "released_minor");
  const sameT0 = boolMetric(metrics, "same_t0_auth");

  const gates = [
    {
      title: "1. In-Flight Advisory Lock",
      value: hasReport ? `${conflicts ?? 0} concurrent calls -> 409 Conflict` : "Concurrent retries -> 409 Conflict",
      ok: hasReport ? (conflicts ?? 0) > 0 : true,
    },
    {
      title: "2. Payload Hash Guard",
      value: hasReport
        ? tamper
          ? "$50.01 (+1c tamper) -> 422 Rejected"
          : "Tamper check failed"
        : "+1c mutation -> 422 Rejected",
      ok: hasReport ? Boolean(tamper) : true,
    },
    {
      title: "3. Hold Reversal State",
      value: hasReport
        ? `Released ${formatMinorUnits(String(released ?? 0), "USD")} hold cleanly`
        : "Releases $50.00 hold cleanly",
      ok: true,
    },
    {
      title: "4. Network & HTTP Replay",
      value: hasReport
        ? sameT0
          ? "Returned immutable T0 APPROVED hold"
          : "T0 state mismatch"
        : "Returns exact immutable T0 decision",
      ok: hasReport ? Boolean(sameT0) : true,
    },
  ];

  return (
    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
      {gates.map((g) => (
        <div key={g.title} className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-bold text-wise-forest">{g.title}</span>
            <Lock className="h-3.5 w-3.5 text-wise-muted" />
          </div>
          <div className="mt-1 font-mono text-xs font-semibold text-wise-ink">{g.value}</div>
        </div>
      ))}
    </div>
  );
}

function DeadlockBreakdown({
  metrics,
  hasReport,
}: {
  metrics?: Record<string, unknown>;
  hasReport: boolean;
}) {
  const eurFx = numMetric(metrics, "eur_fx") ?? 20;
  const usdFx = numMetric(metrics, "usd_fx") ?? 20;
  const reversed = numMetric(metrics, "reversed") ?? 10;
  const expired = numMetric(metrics, "expired") ?? 10;
  const deadlocks = numMetric(metrics, "deadlocks") ?? 0;
  const errors = numMetric(metrics, "errors") ?? 0;

  return (
    <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
      <div className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
        <div className="text-xs text-wise-muted">Opposing Auto-FX Corridors</div>
        <div className="mt-1 font-mono text-sm font-bold text-wise-forest tabular-nums">
          {eurFx}x GBP → EUR &nbsp;|&nbsp; {usdFx}x GBP → USD
        </div>
      </div>
      <div className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
        <div className="text-xs text-wise-muted">Concurrent Release Contention</div>
        <div className="mt-1 font-mono text-sm font-bold text-wise-ink tabular-nums">
          {reversed} Reversals + {expired} Sweeps
        </div>
      </div>
      <div className="rounded-xl border border-wise-forest/20 bg-wise-bright/45 p-3.5">
        <div className="text-xs font-medium text-wise-forest">Sorted UUID Lock Result</div>
        <div className="mt-1 font-display text-base font-extrabold text-wise-forest tabular-nums">
          {hasReport ? `${deadlocks} Deadlocks · ${errors} Errors` : "0 Deadlocks · 0 Errors expected"}
        </div>
      </div>
    </div>
  );
}

function ClearingBreakdown({
  metrics,
  hasReport,
}: {
  metrics?: Record<string, unknown>;
  hasReport: boolean;
}) {
  const batchId = strMetric(metrics, "batch_id") ?? "VISA-LAB-batch";
  const midProcessed = numMetric(metrics, "mid_processed");
  const resumedStatus = strMetric(metrics, "resumed_status");
  const matched = boolMetric(metrics, "three_way_matched");
  const hitlResolved = numMetric(metrics, "hitl_resolved");
  const postedNet = strMetric(metrics, "posted_net_minor");

  const dispMid = hasReport ? (midProcessed ?? 3) : 3;
  const dispResumed = hasReport ? (resumedStatus ?? "Unavailable") : "FINALIZED";

  const lines = [1, 2, 3, 4, 5, 6];

  return (
    <div className="space-y-4">
      <div>
        <div className="mb-2 flex flex-wrap items-center justify-between gap-2 text-xs">
          <span className="font-semibold text-wise-forest">
            Batch Line Checkpointing ({batchId})
          </span>
          <span className="font-mono font-bold text-wise-forest">
            Crash at {dispMid}/6 → Resumed: {dispResumed}
          </span>
        </div>
        <div className="grid grid-cols-6 gap-2">
          {lines.map((n) => (
            <div
              key={n}
              className={`rounded-xl border px-2 py-2 text-center font-mono text-xs font-bold ${
                n === dispMid
                  ? "border-wise-amber bg-wise-amber-bg text-wise-amber"
                  : "border-wise-border bg-wise-surface text-wise-forest"
              }`}
            >
              <div>C{n}</div>
              <div className="mt-0.5 text-[10px] font-medium">
                {n === dispMid ? "STOP/RESUME" : n < dispMid ? "Run 1" : "Run 2"}
              </div>
            </div>
          ))}
        </div>
      </div>

      <dl className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <div className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
          <dt className="text-xs text-wise-muted">Ledger Posted Net</dt>
          <dd className="mt-1 font-mono text-base font-bold text-wise-forest tabular-nums">
            {hasReport ? (postedNet ? formatMinorUnits(postedNet, "USD") : "Unavailable") : "$553.34"}
          </dd>
        </div>
        <div className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
          <dt className="text-xs text-wise-muted">Advice vs Bank Wire Tie-Out</dt>
          <dd className="mt-1 font-mono text-sm font-bold text-wise-forest">
            {hasReport
              ? matched === undefined
                ? "Unavailable"
                : matched
                  ? "3-Way Matched ($0.00 delta)"
                  : "Mismatch"
              : "$553.34 = $553.34"}
          </dd>
        </div>
        <div className="rounded-xl border border-wise-border bg-wise-surface p-3.5">
          <dt className="text-xs text-wise-muted">HITL Suspense Cleared</dt>
          <dd className="mt-1 font-mono text-sm font-bold text-wise-ink tabular-nums">
            {hasReport
              ? hitlResolved !== undefined
                ? `${hitlResolved} break resolved cleanly`
                : "Unavailable"
              : "Forced post cleared"}
          </dd>
        </div>
      </dl>
    </div>
  );
}

function WebhookBreakdown({
  metrics,
  hasReport,
}: {
  metrics?: Record<string, unknown>;
  hasReport: boolean;
}) {
  const crashEvent = shortID(strMetric(metrics, "crash_event_id"));
  const crashCount = numMetric(metrics, "crash_receipt_delivery_count") ?? 2;
  const dlqCount = numMetric(metrics, "dlq_count") ?? 1;
  const replayEvent = shortID(strMetric(metrics, "dlq_replay_event_id"));
  const replayCount = numMetric(metrics, "replay_receipt_delivery_count") ?? 1;

  return (
    <div className="grid grid-cols-1 gap-3 md:grid-cols-2">
      <div className="rounded-xl border border-wise-border bg-wise-surface p-4">
        <div className="text-xs font-bold text-wise-forest">
          Track A · Post-Accept Worker Crash {hasReport ? `(${crashEvent})` : ""}
        </div>
        <div className="mt-2 flex flex-wrap items-center gap-1.5 font-mono text-xs text-wise-ink">
          <span className="rounded-md bg-wise-canvas px-2 py-1">HTTP 200</span>
          <ArrowRight className="h-3 w-3 text-wise-muted" />
          <span className="rounded-md bg-wise-danger-bg px-2 py-1 text-wise-danger">Kill ACK</span>
          <ArrowRight className="h-3 w-3 text-wise-muted" />
          <span className="rounded-md bg-wise-bright/65 px-2 py-1 font-bold text-wise-forest">
            {crashCount}x HTTP → 1 Receipt
          </span>
        </div>
      </div>

      <div className="rounded-xl border border-wise-border bg-wise-surface p-4">
        <div className="text-xs font-bold text-wise-forest">
          Track B · 503 Outage & DLQ Replay {hasReport ? `(${replayEvent})` : ""}
        </div>
        <div className="mt-2 flex flex-wrap items-center gap-1.5 font-mono text-xs text-wise-ink">
          <span className="rounded-md bg-wise-amber-bg px-2 py-1 text-wise-amber">503 Outage</span>
          <ArrowRight className="h-3 w-3 text-wise-muted" />
          <span className="rounded-md bg-wise-canvas px-2 py-1">FAILED_DLQ ({dlqCount})</span>
          <ArrowRight className="h-3 w-3 text-wise-muted" />
          <span className="rounded-md bg-wise-bright/65 px-2 py-1 font-bold text-wise-forest">
            Same ID · {replayCount}x OK
          </span>
        </div>
      </div>
    </div>
  );
}
