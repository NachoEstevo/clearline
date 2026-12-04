"use client";

import React, { useState } from "react";
import { Flame, Play, RefreshCw, Radio, CheckCircle2, RotateCcw, WifiOff } from "lucide-react";
import { api, type MockReceiptDTO, type ScenarioReportDTO, type WebhookDeliveryDTO } from "@/lib/api";
import { formatTimeShort, shortID } from "@/lib/format";

interface ChaosOutboxViewProps {
  deliveries: WebhookDeliveryDTO[];
  receipts: MockReceiptDTO[];
  outageActive: boolean;
  onRefresh: () => Promise<void>;
  onNotify: (msg: string, tone?: "ok" | "error") => void;
}

const SCENARIOS = [
  {
    id: "double-spend-storm",
    title: "200x Double-Spend Storm",
    detail: "200 parallel $100 swipes vs one $100 pocket -> 1 APPROVED, 199 DECLINED, 0 deadlocks.",
  },
  {
    id: "idempotency-race-tamper",
    title: "Idempotency Race & Tamper",
    detail: "Concurrent in-flight 409s + 1c tamper 422 + network retry returning immutable T0 hold.",
  },
  {
    id: "deadlock-torture",
    title: "Auto-FX Deadlock Torture",
    detail: "40 opposing GBP->EUR / GBP->USD swipes racing reversals & expiry sweeps -> 0 PG 40P01.",
  },
  {
    id: "clearing-crash-3way",
    title: "Resumable Clearing + 3-Way Recon",
    detail: "Crash mid-batch at line 3 -> resume FINALIZED -> 3-way tie-out + HITL suspense clear.",
  },
  {
    id: "webhook-crash-dedup",
    title: "Post-Accept Webhook Crash Dedup",
    detail: "Worker crash after HTTP 200 before DB ACK -> 2 deliveries, 1 receipt + DLQ replay.",
  },
];

export function ChaosOutboxView({
  deliveries,
  receipts,
  outageActive,
  onRefresh,
  onNotify,
}: ChaosOutboxViewProps) {
  const [runningId, setRunningId] = useState<string | null>(null);
  const [results, setResults] = useState<Record<string, ScenarioReportDTO>>({});
  const [pumping, setPumping] = useState(false);

  const handleRunScenario = async (id: string) => {
    setRunningId(id);
    try {
      const rep = await api.runScenario(id);
      setResults((prev) => ({ ...prev, [id]: rep }));
      await onRefresh();
      onNotify(`${id}: ${rep.summary} (${rep.duration_ms}ms)`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : `Scenario ${id} failed`, "error");
    } finally {
      setRunningId(null);
    }
  };

  const handleToggleOutage = async () => {
    try {
      const res = await api.setWebhookOutage(!outageActive);
      await onRefresh();
      onNotify(
        res.outage
          ? "Mock Receiver OUTAGE enabled (returning HTTP 503)"
          : "Mock Receiver restored (HTTP 200 HMAC-verified)",
      );
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Failed to toggle outage", "error");
    }
  };

  const handlePump = async () => {
    setPumping(true);
    try {
      const res = await api.pumpWebhooks();
      await onRefresh();
      onNotify(
        `Outbox pump: fanned=${res.fanned_out}, delivered=${res.delivered}, retried=${res.retried}, dlq=${res.dead_lettered}`,
      );
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Outbox pump failed", "error");
    } finally {
      setPumping(false);
    }
  };

  const handleReplay = async (delId: string) => {
    try {
      const res = await api.replayDelivery(delId);
      await api.pumpWebhooks();
      await onRefresh();
      onNotify(`Replayed DLQ delivery ${shortID(res.delivery_id)} preserving event identity`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Replay failed", "error");
    }
  };

  return (
    <div className="space-y-6">
      <section>
        <div className="mb-3 flex items-center gap-2">
          <Flame className="h-5 w-5 text-wise-forest" />
          <h2 className="font-display text-lg font-bold text-wise-forest">
            Deterministic Chaos & Concurrency Lab
          </h2>
        </div>

        <div className="grid gap-4 md:grid-cols-2 lg:grid-cols-3">
          {SCENARIOS.map((sc) => {
            const rep = results[sc.id];
            const busy = runningId === sc.id;
            return (
              <div
                key={sc.id}
                className="flex flex-col justify-between rounded-2xl border border-wise-border bg-wise-surface p-4 shadow-sm"
              >
                <div>
                  <div className="flex items-start justify-between gap-2">
                    <h3 className="font-display text-sm font-bold text-wise-forest">{sc.title}</h3>
                    {rep && (
                      <span className="inline-flex items-center gap-1 rounded-full bg-wise-bright px-2 py-0.5 font-mono text-[10px] font-bold text-wise-forest tabular-nums">
                        <CheckCircle2 className="h-3 w-3" /> {rep.duration_ms}ms
                      </span>
                    )}
                  </div>
                  <p className="mt-1.5 text-xs leading-relaxed text-wise-muted">{sc.detail}</p>
                  {rep && (
                    <div className="mt-3 rounded-xl border border-wise-border bg-wise-canvas p-2.5 font-mono text-[11px] text-wise-forest">
                      <div className="font-bold">
                        Invariants: {rep.invariants_passed ? `${rep.invariant_checks}/${rep.invariant_checks} PASS` : "FAIL"}
                      </div>
                      <div className="mt-0.5 break-words text-wise-muted">{rep.summary}</div>
                    </div>
                  )}
                </div>

                <button
                  type="button"
                  disabled={runningId !== null}
                  onClick={() => void handleRunScenario(sc.id)}
                  className="mt-4 inline-flex w-full items-center justify-center gap-1.5 rounded-full bg-wise-bright px-3.5 py-2 text-xs font-bold text-wise-forest hover:bg-wise-bright-hover disabled:opacity-50"
                >
                  <Play className={`h-3.5 w-3.5 ${busy ? "animate-pulse" : ""}`} />
                  <span>{busy ? "Executing..." : "Run Live Scenario"}</span>
                </button>
              </div>
            );
          })}
        </div>
      </section>

      <div className="grid gap-6 lg:grid-cols-2">
        <section className="rounded-2xl border border-wise-border bg-wise-surface p-5 shadow-sm">
          <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="font-display text-base font-bold text-wise-forest">
                Outbox Webhook Deliveries
              </h2>
              <p className="text-xs text-wise-muted">
                Claim-Commit -&gt; HTTP outside TX -&gt; Fenced lease update.
              </p>
            </div>
            <div className="flex flex-wrap gap-2">
              <button
                type="button"
                onClick={() => void handleToggleOutage()}
                className={`inline-flex items-center gap-1.5 rounded-full px-3 py-1.5 text-xs font-bold ${
                  outageActive
                    ? "bg-wise-danger text-white"
                    : "border border-wise-border bg-wise-surface text-wise-forest hover:bg-wise-subtle"
                }`}
              >
                <WifiOff className="h-3.5 w-3.5" />
                <span>{outageActive ? "Outage ACTIVE (503)" : "Inject 503 Outage"}</span>
              </button>
              <button
                type="button"
                disabled={pumping}
                onClick={() => void handlePump()}
                className="inline-flex items-center gap-1.5 rounded-full bg-wise-forest px-3 py-1.5 text-xs font-semibold text-white hover:bg-wise-forest-soft"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${pumping ? "animate-spin" : ""}`} />
                <span>Pump Outbox</span>
              </button>
            </div>
          </div>

          <div className="max-h-96 overflow-y-auto">
            <table className="w-full border-collapse text-left text-xs">
              <thead>
                <tr className="border-b border-wise-border text-wise-muted">
                  <th className="py-2 pr-2 font-semibold">Event</th>
                  <th className="py-2 pr-2 font-semibold">Status</th>
                  <th className="py-2 pr-2 text-right font-semibold">Tries</th>
                  <th className="py-2 text-right font-semibold">Action</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-wise-border/70">
                {deliveries.map((d) => (
                  <tr key={d.id} className="hover:bg-wise-canvas/60">
                    <td className="py-2 pr-2">
                      <div className="font-mono font-semibold text-wise-ink">{d.event_type}</div>
                      <div className="font-mono text-[11px] text-wise-muted">
                        ev:{shortID(d.outbox_event_id)}
                      </div>
                    </td>
                    <td className="py-2 pr-2">
                      <span
                        className={`rounded-full px-2 py-0.5 font-mono text-[10px] font-bold ${
                          d.status === "DELIVERED"
                            ? "bg-wise-bright text-wise-forest"
                            : d.status === "FAILED_DLQ"
                              ? "bg-wise-danger-bg text-wise-danger"
                              : "bg-wise-amber-bg text-wise-amber"
                        }`}
                      >
                        {d.status}
                      </span>
                    </td>
                    <td className="py-2 pr-2 text-right font-mono tabular-nums">{d.attempt_count}</td>
                    <td className="py-2 text-right">
                      {d.status === "FAILED_DLQ" ? (
                        <button
                          type="button"
                          onClick={() => void handleReplay(d.id)}
                          className="inline-flex items-center gap-1 rounded-full bg-wise-bright px-2.5 py-1 text-[11px] font-bold text-wise-forest hover:bg-wise-bright-hover"
                        >
                          <RotateCcw className="h-3 w-3" /> Replay
                        </button>
                      ) : (
                        <span className="font-mono text-[11px] text-wise-muted">
                          {d.last_http_code || "—"}
                        </span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>

        <section className="rounded-2xl border border-wise-border bg-wise-surface p-5 shadow-sm">
          <div className="mb-4 flex items-center gap-2">
            <Radio className="h-5 w-5 text-wise-forest" />
            <div>
              <h2 className="font-display text-base font-bold text-wise-forest">
                Mock Receiver Durable Dedup Receipts
              </h2>
              <p className="text-xs text-wise-muted">
                Verified Stripe-style `t=...,v1=...` envelopes deduplicated by `UNIQUE(event_id)`.
              </p>
            </div>
          </div>

          <div className="max-h-96 overflow-y-auto">
            <table className="w-full border-collapse text-left text-xs">
              <thead>
                <tr className="border-b border-wise-border text-wise-muted">
                  <th className="py-2 pr-2 font-semibold">Event ID / Type</th>
                  <th className="py-2 pr-2 font-semibold">HMAC</th>
                  <th className="py-2 pr-2 text-right font-semibold">Deliveries</th>
                  <th className="py-2 text-right font-semibold">Received</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-wise-border/70">
                {receipts.map((r) => (
                  <tr key={r.id} className="hover:bg-wise-canvas/60">
                    <td className="py-2 pr-2">
                      <div className="font-mono font-semibold text-wise-ink">{r.event_type}</div>
                      <div className="font-mono text-[11px] text-wise-muted">{shortID(r.event_id)}</div>
                    </td>
                    <td className="py-2 pr-2">
                      <span
                        className={`rounded-full px-2 py-0.5 font-mono text-[10px] font-bold ${
                          r.signature_verified
                            ? "bg-wise-bright text-wise-forest"
                            : "bg-wise-danger-bg text-wise-danger"
                        }`}
                      >
                        {r.signature_verified ? "VERIFIED" : "INVALID"}
                      </span>
                    </td>
                    <td className="py-2 pr-2 text-right font-mono font-bold text-wise-forest tabular-nums">
                      {r.delivery_count}x (1 row)
                    </td>
                    <td className="py-2 text-right font-mono text-[11px] text-wise-muted tabular-nums">
                      {formatTimeShort(r.received_at)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      </div>
    </div>
  );
}
