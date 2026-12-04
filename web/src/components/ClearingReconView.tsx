"use client";

import React, { useState } from "react";
import { Scale, CheckCircle2, AlertTriangle, Layers } from "lucide-react";
import { api, ApiError, type BreakItemDTO, type ClearingBatchDTO } from "@/lib/api";
import { formatMinorUnits, formatTimeShort, shortID } from "@/lib/format";

interface ClearingReconViewProps {
  batches: ClearingBatchDTO[];
  breaks: BreakItemDTO[];
  breaksLoaded: boolean;
  onRefresh: () => Promise<void>;
  onNotify: (msg: string, tone?: "ok" | "error") => void;
}

export function ClearingReconView({
  batches,
  breaks,
  breaksLoaded,
  onRefresh,
  onNotify,
}: ClearingReconViewProps) {
  const [statusFilter, setStatusFilter] = useState<"OPEN" | "ALL">("OPEN");
  const [actorId, setActorId] = useState("ops-lead@acme.dev");
  const [reasonCode, setReasonCode] = useState("OPS_ATTESTED");
  const [resolvingId, setResolvingId] = useState<string | null>(null);
  const [runningBatchDemo, setRunningBatchDemo] = useState(false);

  const visibleBreaks =
    statusFilter === "OPEN" ? breaks.filter((b) => b.status === "OPEN" || b.status === "INVESTIGATING") : breaks;

  const handleRunCrashResume = async () => {
    setRunningBatchDemo(true);
    try {
      const rep = await api.runScenario("clearing-crash-3way");
      await onRefresh();
      onNotify(`Batch Crash/Resume + 3-Way Proof: ${rep.summary}`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Clearing scenario failed", "error");
    } finally {
      setRunningBatchDemo(false);
    }
  };

  const handleResolve = async (b: BreakItemDTO, action: string, staleTest = false) => {
    setResolvingId(b.id);
    try {
      const idemKey = `ui-res-${b.id}-${Date.now()}`;
      const versionToSend = staleTest ? b.version + 99 : b.version;
      const updated = await api.resolveBreak(b.id, idemKey, {
        action,
        expected_version: versionToSend,
        actor_id: actorId.trim() || "ops-console",
        reason_code: reasonCode.trim() || "ATTESTED",
        note: `Resolved via Operator Console (${action})`,
      });
      await onRefresh();
      onNotify(`Break ${shortID(b.id)} -> ${updated.status} (v${updated.version})`);
    } catch (err) {
      if (err instanceof ApiError) {
        onNotify(`${err.status} ${err.code}: ${err.message}`, "error");
      } else {
        onNotify(err instanceof Error ? err.message : "Resolve break failed", "error");
      }
    } finally {
      setResolvingId(null);
    }
  };

  return (
    <div className="space-y-6">
      <section className="rounded-2xl border border-wise-border bg-wise-surface p-5 shadow-sm">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <Layers className="h-5 w-5 text-wise-forest" />
            <div>
              <h2 className="font-display text-lg font-bold text-wise-forest">
                T+1 Resumable Clearing Batches & 3-Way Tie-Out
              </h2>
              <p className="text-xs text-wise-muted">
                Line-level idempotency guarantees crash resume (`StopAfterLine`) never double-captures or breaks FBO batch totals.
              </p>
            </div>
          </div>
          <button
            type="button"
            disabled={runningBatchDemo}
            onClick={() => void handleRunCrashResume()}
            className="rounded-full bg-wise-bright px-4 py-2 text-xs font-bold text-wise-forest hover:bg-wise-bright-hover disabled:opacity-50"
          >
            {runningBatchDemo ? "Running Crash/Resume..." : "Simulate Mid-Batch Crash + 3-Way Tie-Out"}
          </button>
        </div>

        {batches.length === 0 ? (
          <div className="rounded-xl border border-dashed border-wise-border bg-wise-canvas p-6 text-center text-xs text-wise-muted">
            No clearing batches ingested yet. Click &ldquo;Simulate Mid-Batch Crash + 3-Way Tie-Out&rdquo; above to stage and finalize a live batch.
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full border-collapse text-left text-xs">
              <thead>
                <tr className="border-b border-wise-border text-wise-muted">
                  <th className="py-2 pr-3 font-semibold">Batch ID</th>
                  <th className="py-2 pr-3 font-semibold">Network</th>
                  <th className="py-2 pr-3 font-semibold">Status</th>
                  <th className="py-2 pr-3 text-right font-semibold">Records</th>
                  <th className="py-2 pr-3 text-right font-semibold">Declared Net</th>
                  <th className="py-2 pr-3 text-right font-semibold">Posted Net</th>
                  <th className="py-2 pr-3 text-right font-semibold">Excluded</th>
                  <th className="py-2 text-right font-semibold">Finalized</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-wise-border/70">
                {batches.map((b) => (
                  <tr key={b.id} className="hover:bg-wise-canvas/60">
                    <td className="py-2.5 pr-3 font-mono font-semibold text-wise-forest">{b.batch_id}</td>
                    <td className="py-2.5 pr-3 font-mono">{b.network}</td>
                    <td className="py-2.5 pr-3">
                      <span
                        className={`rounded-full px-2 py-0.5 font-mono text-[11px] font-bold ${
                          b.status === "FINALIZED"
                            ? "bg-wise-bright text-wise-forest"
                            : b.status === "QUARANTINED"
                              ? "bg-wise-danger-bg text-wise-danger"
                              : "bg-wise-amber-bg text-wise-amber"
                        }`}
                      >
                        {b.status}
                      </span>
                    </td>
                    <td className="py-2.5 pr-3 text-right font-mono tabular-nums">{b.record_count}</td>
                    <td className="py-2.5 pr-3 text-right font-mono tabular-nums">
                      {formatMinorUnits(b.declared_net_settlement_minor, b.settlement_currency)}
                    </td>
                    <td className="py-2.5 pr-3 text-right font-mono font-bold text-wise-forest tabular-nums">
                      {formatMinorUnits(b.posted_net_settlement_minor, b.settlement_currency)}
                    </td>
                    <td className="py-2.5 pr-3 text-right font-mono text-wise-muted tabular-nums">
                      {formatMinorUnits(b.excluded_net_settlement_minor, b.settlement_currency)}
                    </td>
                    <td className="py-2.5 text-right font-mono text-[11px] text-wise-muted tabular-nums">
                      {b.finalized_at ? formatTimeShort(b.finalized_at) : "—"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <section className="rounded-2xl border border-wise-border bg-wise-surface p-5 shadow-sm">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2.5">
            <Scale className="h-5 w-5 text-wise-forest" />
            <div>
              <h2 className="font-display text-lg font-bold text-wise-forest">
                HITL Reconciliation & Suspense Workbench
              </h2>
              <p className="text-xs text-wise-muted">
                Every resolution posts a sealed compensating journal, records an immutable audit event, and enforces optimistic version locking (`expected_version`).
              </p>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2 text-xs">
            <input
              value={actorId}
              onChange={(e) => setActorId(e.target.value)}
              placeholder="actor_id"
              className="rounded-full border border-wise-border px-3 py-1 font-mono text-xs focus:border-wise-forest focus:outline-none"
            />
            <input
              value={reasonCode}
              onChange={(e) => setReasonCode(e.target.value)}
              placeholder="reason_code"
              className="rounded-full border border-wise-border px-3 py-1 font-mono text-xs focus:border-wise-forest focus:outline-none"
            />
            <div className="inline-flex rounded-full border border-wise-border p-0.5">
              {(["OPEN", "ALL"] as const).map((f) => (
                <button
                  key={f}
                  type="button"
                  onClick={() => setStatusFilter(f)}
                  className={`rounded-full px-3 py-1 font-semibold ${
                    statusFilter === f ? "bg-wise-forest text-white" : "text-wise-muted"
                  }`}
                >
                  {f}
                </button>
              ))}
            </div>
          </div>
        </div>

        {!breaksLoaded ? (
          <div className="rounded-xl border border-dashed border-wise-border bg-wise-canvas p-6 text-center text-xs text-wise-muted">
            Waiting for Clearline reconciliation break stream...
          </div>
        ) : visibleBreaks.length === 0 ? (
          <div className="flex items-center justify-center gap-2 rounded-xl border border-wise-border bg-wise-canvas p-6 text-xs font-medium text-wise-forest">
            <CheckCircle2 className="h-4 w-4 text-wise-forest" />
            <span>Zero open breaks remaining. RECON_SUSPENSE clears cleanly against Invariant #6.</span>
          </div>
        ) : (
          <div className="space-y-3">
            {visibleBreaks.map((b) => {
              const isOpen = b.status === "OPEN" || b.status === "INVESTIGATING";
              return (
                <div
                  key={b.id}
                  className="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-wise-border bg-wise-canvas/50 p-4"
                >
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <span
                        className={`inline-flex items-center gap-1 rounded-full px-2.5 py-0.5 font-mono text-[11px] font-bold ${
                          b.severity === "HIGH" || b.severity === "CRITICAL"
                            ? "bg-wise-danger-bg text-wise-danger"
                            : "bg-wise-subtle text-wise-forest"
                        }`}
                      >
                        <AlertTriangle className="h-3 w-3" /> {b.break_code}
                      </span>
                      <span className="rounded-full bg-wise-surface px-2 py-0.5 font-mono text-[11px] font-semibold text-wise-ink">
                        {b.status} • v{b.version}
                      </span>
                      <span className="font-mono text-xs text-wise-muted">{shortID(b.id)}</span>
                    </div>
                    <div className="mt-1.5 flex flex-wrap items-center gap-4 text-xs">
                      <span>
                        Variance:{" "}
                        <strong className="font-mono text-wise-ink tabular-nums">
                          {formatMinorUnits(b.variance_amount_minor, b.currency)}
                        </strong>
                      </span>
                      {b.suspense_item_id && (
                        <span>
                          Open Suspense:{" "}
                          <strong className="font-mono text-wise-danger tabular-nums">
                            {formatMinorUnits(b.suspense_remaining_minor || "0", b.currency)}
                          </strong>
                        </span>
                      )}
                      <span className="font-mono text-[11px] text-wise-muted tabular-nums">
                        {formatTimeShort(b.created_at)}
                      </span>
                    </div>
                  </div>

                  {isOpen && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      {b.suspense_item_id && b.organization_id && (
                        <button
                          type="button"
                          disabled={resolvingId === b.id}
                          onClick={() => void handleResolve(b, "POST_TO_CARDHOLDER")}
                          className="rounded-full bg-wise-bright px-3 py-1.5 text-xs font-bold text-wise-forest hover:bg-wise-bright-hover"
                        >
                          Post to Cardholder
                        </button>
                      )}
                      <button
                        type="button"
                        disabled={resolvingId === b.id}
                        onClick={() => void handleResolve(b, "OPS_WRITEOFF")}
                        className="rounded-full border border-wise-border bg-wise-surface px-3 py-1.5 text-xs font-semibold text-wise-forest hover:bg-wise-subtle"
                      >
                        Ops Write-off
                      </button>
                      <button
                        type="button"
                        disabled={resolvingId === b.id}
                        onClick={() => void handleResolve(b, "FILE_CHARGEBACK")}
                        className="rounded-full border border-wise-border bg-wise-surface px-3 py-1.5 text-xs font-semibold text-wise-forest hover:bg-wise-subtle"
                      >
                        File Chargeback
                      </button>
                      <button
                        type="button"
                        disabled={resolvingId === b.id}
                        onClick={() => void handleResolve(b, "OPS_WRITEOFF", true)}
                        title="Demonstrate optimistic concurrency 409 rejection with stale expected_version"
                        className="rounded-full border border-wise-danger/40 bg-wise-danger-bg px-3 py-1.5 text-xs font-semibold text-wise-danger hover:bg-wise-danger/10"
                      >
                        Test Stale v (409)
                      </button>
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}
      </section>
    </div>
  );
}
