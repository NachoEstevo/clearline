"use client";

import React, { useState } from "react";
import { CheckCircle2, AlertTriangle, ChevronRight, Play, Info } from "lucide-react";
import { api, ApiError, type BreakItemDTO, type ClearingBatchDTO } from "@/lib/api";
import { formatMinorUnits, formatTimeShort, shortID } from "@/lib/format";
import { OverlayModal } from "@/components/ui/OverlayModal";
import { Tooltip } from "@/components/ui/Tooltip";

interface ClearingReconViewProps {
  batches: ClearingBatchDTO[];
  breaks: BreakItemDTO[];
  breaksLoaded: boolean;
  statusFilter: "OPEN" | "ALL";
  onStatusFilterChange: (next: "OPEN" | "ALL") => void;
  onRefresh: () => Promise<void>;
  onNotify: (msg: string, tone?: "ok" | "error") => void;
}

export function ClearingReconView({
  batches,
  breaks,
  breaksLoaded,
  statusFilter,
  onStatusFilterChange,
  onRefresh,
  onNotify,
}: ClearingReconViewProps) {
  const [actorId, setActorId] = useState("ops-lead@clearline.dev");
  const [reasonCode, setReasonCode] = useState("OPS_ATTESTED");
  const [resolvingId, setResolvingId] = useState<string | null>(null);
  const [runningBatchDemo, setRunningBatchDemo] = useState(false);

  const [inspectBatchId, setInspectBatchId] = useState<string | null>(null);
  const [inspectBreakId, setInspectBreakId] = useState<string | null>(null);

  const inspectBatch = batches.find((b) => b.id === inspectBatchId) ?? null;
  const inspectBreak = breaks.find((b) => b.id === inspectBreakId) ?? null;

  const visibleBreaks =
    statusFilter === "OPEN" ? breaks.filter((b) => b.status === "OPEN" || b.status === "INVESTIGATING") : breaks;

  const handleRunCrashResume = async () => {
    setRunningBatchDemo(true);
    try {
      const rep = await api.runScenario("clearing-crash-3way");
      await onRefresh();
      onNotify(`Clearing crash/resume + 3-way tie-out complete · ${rep.summary}`);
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
        reason_code: reasonCode.trim() || "OPS_ATTESTED",
        note: `Resolved via Operator Console (${action})`,
      });
      await onRefresh();
      setInspectBreakId(null);
      onNotify(`Break ${shortID(b.id)} resolved as ${updated.status} (v${updated.version})`);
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
    <div className="space-y-8">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="font-display text-3xl font-extrabold tracking-tight text-wise-forest">
            Settlement
          </h1>
          <p className="mt-1 text-sm text-wise-muted">
            Resumable T+1 clearing batches, 3-way bank tie-out, and HITL suspense resolution.
          </p>
        </div>

        <Tooltip
          content="Stages a Visa clearing batch, crashes mid-file, resumes cleanly without double-capture, and opens a break for HITL resolution."
          align="right"
        >
          <button
            type="button"
            disabled={runningBatchDemo}
            onClick={() => void handleRunCrashResume()}
            className="inline-flex h-11 items-center gap-2 rounded-full bg-wise-bright px-5 text-sm font-bold text-wise-forest transition-colors hover:bg-wise-bright-hover disabled:opacity-50"
          >
            <Play className="h-4 w-4" />
            <span>{runningBatchDemo ? "Running demo..." : "Run clearing demo"}</span>
          </button>
        </Tooltip>
      </div>

      {/* Clearing Batches */}
      <section className="rounded-3xl border border-wise-border bg-wise-surface p-6 shadow-xs sm:p-7">
        <div className="mb-5 flex items-center justify-between gap-3">
          <div>
            <h2 className="font-display text-lg font-bold text-wise-forest">Clearing Batches</h2>
            <p className="text-xs text-wise-muted">
              Click any batch to inspect 3-way settlement totals against network advice & FBO wire.
            </p>
          </div>
          <span className="text-xs font-medium text-wise-muted tabular-nums">
            {batches.length} {batches.length === 1 ? "batch" : "batches"}
          </span>
        </div>

        {batches.length === 0 ? (
          <div className="rounded-2xl border border-dashed border-wise-border bg-wise-canvas/60 p-8 text-center text-sm text-wise-muted">
            No clearing batches ingested yet. Click &ldquo;Run clearing demo&rdquo; to simulate crash-safe T+1 settlement.
          </div>
        ) : (
          <div className="divide-y divide-wise-border">
            {batches.map((b) => (
              <button
                key={b.id}
                type="button"
                onClick={() => setInspectBatchId(b.id)}
                className="group flex w-full items-center justify-between gap-4 py-4 text-left transition-colors hover:bg-wise-canvas/50"
              >
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2.5">
                    <span className="font-mono text-sm font-bold text-wise-forest">{b.batch_id}</span>
                    <span
                      className={`rounded-full px-2.5 py-0.5 text-[11px] font-bold ${
                        b.status === "FINALIZED"
                          ? "bg-wise-bright/65 text-wise-forest"
                          : b.status === "QUARANTINED"
                            ? "bg-wise-danger-bg text-wise-danger"
                            : "bg-wise-amber-bg text-wise-amber"
                      }`}
                    >
                      {b.status}
                    </span>
                  </div>
                  <div className="mt-1 text-xs text-wise-muted">
                    {b.network} · {b.record_count} records ·{" "}
                    {b.finalized_at ? `Finalized ${formatTimeShort(b.finalized_at)}` : "Pending"}
                  </div>
                </div>

                <div className="flex shrink-0 items-center gap-3">
                  <div className="text-right">
                    <div className="font-display text-base font-bold text-wise-forest tabular-nums">
                      {formatMinorUnits(b.posted_net_settlement_minor, b.settlement_currency)}
                    </div>
                    <div className="text-xs text-wise-muted">Posted net</div>
                  </div>
                  <ChevronRight className="h-4 w-4 text-wise-muted transition-transform duration-150 group-hover:translate-x-0.5 group-hover:text-wise-forest" />
                </div>
              </button>
            ))}
          </div>
        )}
      </section>

      {/* Reconciliation Breaks */}
      <section className="rounded-3xl border border-wise-border bg-wise-surface p-6 shadow-xs sm:p-7">
        <div className="mb-5 flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="font-display text-lg font-bold text-wise-forest">
              Reconciliation Breaks
            </h2>
            <p className="text-xs text-wise-muted">
              Click any break to post a sealed compensating journal with optimistic locking.
            </p>
          </div>

          <div className="inline-flex rounded-full border border-wise-border p-1">
            {(["OPEN", "ALL"] as const).map((f) => (
              <button
                key={f}
                type="button"
                onClick={() => onStatusFilterChange(f)}
                className={`rounded-full px-3.5 py-1 text-xs font-bold transition-colors ${
                  statusFilter === f ? "bg-wise-forest text-white" : "text-wise-muted"
                }`}
              >
                {f === "OPEN" ? "Open" : "All"}
              </button>
            ))}
          </div>
        </div>

        {!breaksLoaded ? (
          <div className="rounded-2xl border border-dashed border-wise-border bg-wise-canvas/60 p-8 text-center text-sm text-wise-muted">
            Loading reconciliation break stream...
          </div>
        ) : visibleBreaks.length === 0 ? (
          <div className="flex items-center justify-center gap-2.5 rounded-2xl border border-wise-border bg-wise-canvas/60 p-8 text-sm font-medium text-wise-forest">
            <CheckCircle2 className="h-4 w-4 text-wise-forest" />
            <span>Zero open breaks. Suspense clears cleanly against Invariant #6.</span>
          </div>
        ) : (
          <div className="divide-y divide-wise-border">
            {visibleBreaks.map((b) => (
              <button
                key={b.id}
                type="button"
                onClick={() => setInspectBreakId(b.id)}
                className="group flex w-full items-center justify-between gap-4 py-4 text-left transition-colors hover:bg-wise-canvas/50"
              >
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2.5">
                    <span
                      className={`inline-flex items-center gap-1 rounded-full px-2.5 py-0.5 text-[11px] font-bold ${
                        b.severity === "HIGH" || b.severity === "CRITICAL"
                          ? "bg-wise-danger-bg text-wise-danger"
                          : "bg-wise-subtle text-wise-forest"
                      }`}
                    >
                      <AlertTriangle className="h-3 w-3" /> {b.break_code}
                    </span>
                    <span className="rounded-full bg-wise-canvas px-2.5 py-0.5 font-mono text-[11px] font-semibold text-wise-ink">
                      {b.status} · v{b.version}
                    </span>
                  </div>
                  <div className="mt-1 text-xs text-wise-muted">
                    {shortID(b.id)} · {formatTimeShort(b.created_at)}
                  </div>
                </div>

                <div className="flex shrink-0 items-center gap-3">
                  <div className="text-right">
                    <div className="font-display text-base font-bold text-wise-ink tabular-nums">
                      {formatMinorUnits(b.variance_amount_minor, b.currency)}
                    </div>
                    <div className="text-xs text-wise-muted">Variance</div>
                  </div>
                  <span className="rounded-full border border-wise-border bg-wise-surface px-3 py-1 text-xs font-semibold text-wise-forest group-hover:bg-wise-subtle">
                    Review
                  </span>
                </div>
              </button>
            ))}
          </div>
        )}
      </section>

      {/* Batch Detail Modal */}
      <OverlayModal
        open={Boolean(inspectBatch)}
        onClose={() => setInspectBatchId(null)}
        title={inspectBatch ? `Batch ${inspectBatch.batch_id}` : "Clearing Batch"}
        subtitle={inspectBatch ? `${inspectBatch.network} · Settlement ${inspectBatch.settlement_date}` : undefined}
        badge={
          inspectBatch && (
            <span className="rounded-full bg-wise-bright px-2.5 py-0.5 text-xs font-bold text-wise-forest">
              {inspectBatch.status}
            </span>
          )
        }
      >
        {inspectBatch && (
          <div className="space-y-5">
            <dl className="grid grid-cols-3 gap-3 text-sm">
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Declared Net</dt>
                <dd className="mt-1 font-mono font-bold text-wise-ink tabular-nums">
                  {formatMinorUnits(
                    inspectBatch.declared_net_settlement_minor,
                    inspectBatch.settlement_currency,
                  )}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Posted Net</dt>
                <dd className="mt-1 font-mono font-bold text-wise-forest tabular-nums">
                  {formatMinorUnits(
                    inspectBatch.posted_net_settlement_minor,
                    inspectBatch.settlement_currency,
                  )}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Excluded Net</dt>
                <dd className="mt-1 font-mono font-bold text-wise-muted tabular-nums">
                  {formatMinorUnits(
                    inspectBatch.excluded_net_settlement_minor,
                    inspectBatch.settlement_currency,
                  )}
                </dd>
              </div>
            </dl>

            <div className="space-y-2 rounded-2xl border border-wise-border p-4 text-xs">
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Record Count</span>
                <span className="font-mono font-semibold text-wise-ink tabular-nums">
                  {inspectBatch.record_count}
                </span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Finalized At</span>
                <span className="font-mono text-wise-ink tabular-nums">
                  {inspectBatch.finalized_at ? formatTimeShort(inspectBatch.finalized_at) : "—"}
                </span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Batch UUID</span>
                <span className="font-mono text-wise-ink">{inspectBatch.id}</span>
              </div>
            </div>
          </div>
        )}
      </OverlayModal>

      {/* HITL Break Resolution Modal */}
      <OverlayModal
        open={Boolean(inspectBreak)}
        onClose={() => setInspectBreakId(null)}
        title={inspectBreak ? inspectBreak.break_code : "Reconciliation Break"}
        subtitle={inspectBreak ? `Break ${shortID(inspectBreak.id)}` : undefined}
        badge={
          inspectBreak && (
            <span className="rounded-full bg-wise-subtle px-2.5 py-0.5 font-mono text-xs font-bold text-wise-forest">
              {inspectBreak.status} · v{inspectBreak.version}
            </span>
          )
        }
        maxWidthClass="max-w-xl"
      >
        {inspectBreak && (
          <div className="space-y-6">
            <dl className="grid grid-cols-2 gap-4 text-sm">
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Variance Amount</dt>
                <dd className="mt-1 font-mono text-lg font-bold text-wise-ink tabular-nums">
                  {formatMinorUnits(inspectBreak.variance_amount_minor, inspectBreak.currency)}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Open Suspense</dt>
                <dd className="mt-1 font-mono text-lg font-bold text-wise-danger tabular-nums">
                  {inspectBreak.suspense_item_id
                    ? formatMinorUnits(inspectBreak.suspense_remaining_minor || "0", inspectBreak.currency)
                    : "—"}
                </dd>
              </div>
            </dl>

            {(inspectBreak.status === "OPEN" || inspectBreak.status === "INVESTIGATING") && (
              <>
                <div className="grid grid-cols-2 gap-3">
                  <div>
                    <label className="mb-1.5 block text-xs font-semibold text-wise-muted">
                      Actor ID
                    </label>
                    <input
                      value={actorId}
                      onChange={(e) => setActorId(e.target.value)}
                      className="h-10 w-full rounded-xl border border-wise-border px-3 font-mono text-xs text-wise-ink focus:border-wise-forest focus:outline-none"
                    />
                  </div>
                  <div>
                    <label className="mb-1.5 flex items-center gap-1 text-xs font-semibold text-wise-muted">
                      <span>Reason Code</span>
                      <Tooltip content="Sent with expected_version and Idempotency-Key for immutable audit logging.">
                        <Info className="h-3.5 w-3.5 cursor-help" />
                      </Tooltip>
                    </label>
                    <input
                      value={reasonCode}
                      onChange={(e) => setReasonCode(e.target.value)}
                      className="h-10 w-full rounded-xl border border-wise-border px-3 font-mono text-xs text-wise-ink focus:border-wise-forest focus:outline-none"
                    />
                  </div>
                </div>

                <div className="space-y-2.5">
                  <div className="text-xs font-semibold uppercase tracking-wider text-wise-muted">
                    Compensating Journal Actions
                  </div>
                  <div className="flex flex-wrap gap-2">
                    {inspectBreak.suspense_item_id && inspectBreak.organization_id && (
                      <button
                        type="button"
                        disabled={resolvingId === inspectBreak.id}
                        onClick={() => void handleResolve(inspectBreak, "POST_TO_CARDHOLDER")}
                        className="rounded-full bg-wise-bright px-4 py-2 text-xs font-bold text-wise-forest hover:bg-wise-bright-hover disabled:opacity-50"
                      >
                        Post to Cardholder
                      </button>
                    )}
                    <button
                      type="button"
                      disabled={resolvingId === inspectBreak.id}
                      onClick={() => void handleResolve(inspectBreak, "OPS_WRITEOFF")}
                      className="rounded-full border border-wise-border bg-wise-surface px-4 py-2 text-xs font-semibold text-wise-forest hover:bg-wise-subtle disabled:opacity-50"
                    >
                      Ops Write-off
                    </button>
                    <button
                      type="button"
                      disabled={resolvingId === inspectBreak.id}
                      onClick={() => void handleResolve(inspectBreak, "FILE_CHARGEBACK")}
                      className="rounded-full border border-wise-border bg-wise-surface px-4 py-2 text-xs font-semibold text-wise-forest hover:bg-wise-subtle disabled:opacity-50"
                    >
                      File Chargeback
                    </button>
                    <button
                      type="button"
                      disabled={resolvingId === inspectBreak.id}
                      onClick={() => void handleResolve(inspectBreak, "OPS_WRITEOFF", true)}
                      className="rounded-full border border-wise-danger/30 bg-wise-danger-bg px-4 py-2 text-xs font-semibold text-wise-danger hover:bg-wise-danger/10 disabled:opacity-50"
                    >
                      Test Stale Version (409)
                    </button>
                  </div>
                </div>
              </>
            )}
          </div>
        )}
      </OverlayModal>
    </div>
  );
}
