"use client";

import React, { useEffect, useState } from "react";
import {
  Flame,
  ShieldAlert,
  Shuffle,
  Layers,
  Webhook,
  Play,
  RefreshCw,
  RotateCcw,
  WifiOff,
  ChevronRight,
  CheckCircle2,
} from "lucide-react";
import { api, type MockReceiptDTO, type ScenarioReportDTO, type WebhookDeliveryDTO } from "@/lib/api";
import { formatTimeShort, shortID } from "@/lib/format";
import { OverlayModal } from "@/components/ui/OverlayModal";
import { SuccessCheck } from "@/components/ui/SuccessCheck";
import { ChaosScenarioVisualizer, type ScenarioId } from "@/components/ChaosScenarioVisualizer";

interface ChaosOutboxViewProps {
  deliveries: WebhookDeliveryDTO[];
  receipts: MockReceiptDTO[];
  outageActive: boolean;
  scenarioResults: Record<string, ScenarioReportDTO>;
  activeScenarioId?: string | null;
  onScenarioResult: (rep: ScenarioReportDTO) => void;
  onRefresh: () => Promise<void>;
  onNotify: (msg: string, tone?: "ok" | "error") => void;
}

const SCENARIOS: {
  id: ScenarioId;
  title: string;
  detail: string;
  icon: React.ComponentType<{ className?: string }>;
}[] = [
  {
    id: "double-spend-storm",
    title: "Double-Spend Storm",
    detail: "Race 200 concurrent swipes against one pocket with zero deadlocks.",
    icon: Flame,
  },
  {
    id: "idempotency-race-tamper",
    title: "Idempotency & Tamper",
    detail: "Verify in-flight 409 conflicts, 1c tamper 422s, and immutable replays.",
    icon: ShieldAlert,
  },
  {
    id: "deadlock-torture",
    title: "Auto-FX Deadlock Torture",
    detail: "Interleave opposing FX corridors against reversals and expiry sweeps.",
    icon: Shuffle,
  },
  {
    id: "clearing-crash-3way",
    title: "Clearing Crash & 3-Way",
    detail: "Stop mid-batch at line 3, resume cleanly, and reconcile bank totals.",
    icon: Layers,
  },
  {
    id: "webhook-crash-dedup",
    title: "Outbox Crash Dedup",
    detail: "Kill worker before DB ack and prove exact event deduplication.",
    icon: Webhook,
  },
];

export function ChaosOutboxView({
  deliveries,
  receipts,
  outageActive,
  scenarioResults,
  activeScenarioId,
  onScenarioResult,
  onRefresh,
  onNotify,
}: ChaosOutboxViewProps) {
  const isScenarioId = (id?: string | null): id is ScenarioId =>
    SCENARIOS.some((s) => s.id === id);

  const [selectedScenarioId, setSelectedScenarioId] = useState<ScenarioId>(() =>
    isScenarioId(activeScenarioId) ? activeScenarioId : "double-spend-storm",
  );
  const [runningId, setRunningId] = useState<ScenarioId | null>(null);
  const [pumping, setPumping] = useState(false);

  const [inspectScenarioKey, setInspectScenarioKey] = useState<string | null>(null);
  const [inspectDeliveryId, setInspectDeliveryId] = useState<string | null>(null);
  const [inspectReceiptId, setInspectReceiptId] = useState<string | null>(null);

  useEffect(() => {
    if (isScenarioId(activeScenarioId)) {
      setSelectedScenarioId(activeScenarioId);
    }
  }, [activeScenarioId]);

  const inspectScenario = inspectScenarioKey ? scenarioResults[inspectScenarioKey] ?? null : null;
  const inspectDelivery = deliveries.find((d) => d.id === inspectDeliveryId) ?? null;
  const inspectReceipt = receipts.find((r) => r.id === inspectReceiptId) ?? null;

  const handleRunScenario = async (id: ScenarioId) => {
    setSelectedScenarioId(id);
    setRunningId(id);
    try {
      const rep = await api.runScenario(id);
      onScenarioResult(rep);
      await onRefresh();
      onNotify(`${id} passed in ${rep.duration_ms}ms`);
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
        res.outage ? "Mock receiver set to HTTP 503 outage" : "Mock receiver restored (HTTP 200)",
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
        `Outbox pumped: delivered ${res.delivered}, retried ${res.retried}, dlq ${res.dead_lettered}`,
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
      setInspectDeliveryId(null);
      onNotify(`Replayed DLQ delivery ${shortID(res.delivery_id)} preserving event identity`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Replay failed", "error");
    }
  };

  return (
    <div className="space-y-10">
      <section className="space-y-6">
        <div>
          <h1 className="font-display text-3xl font-extrabold tracking-tight text-wise-forest">
            Chaos Lab
          </h1>
          <p className="mt-1 text-sm text-wise-muted">
            Select any fault scenario to inspect what PostgreSQL guarantees beneath the hood, then run it live.
          </p>
        </div>

        <div className="grid grid-cols-1 gap-5 md:grid-cols-2 lg:grid-cols-3">
          {SCENARIOS.map((sc) => {
            const Icon = sc.icon;
            const rep = scenarioResults[sc.id];
            const busy = runningId === sc.id;
            const selected = selectedScenarioId === sc.id;
            return (
              <div
                key={sc.id}
                className={`flex flex-col justify-between rounded-3xl border bg-wise-surface p-6 shadow-xs transition-all duration-200 hover:border-wise-forest/40 hover:shadow-md ${
                  selected ? "border-wise-forest/60 ring-2 ring-wise-bright/70" : "border-wise-border"
                }`}
              >
                <button
                  type="button"
                  aria-pressed={selected}
                  onClick={() => setSelectedScenarioId(sc.id)}
                  className="rounded-xl text-left focus:outline-none focus-visible:ring-2 focus-visible:ring-wise-forest/40"
                >
                  <div className="flex items-start justify-between gap-3">
                    <span className="flex h-11 w-11 items-center justify-center rounded-2xl bg-wise-subtle text-wise-forest">
                      <Icon className="h-5 w-5" />
                    </span>

                    {rep && (
                      <span className="inline-flex items-center gap-1.5 rounded-full bg-wise-bright/70 px-3 py-1 text-xs font-bold text-wise-forest tabular-nums">
                        <SuccessCheck active={true} triggerKey={rep.duration_ms} size={14} />
                        <span>Passed · {rep.duration_ms}ms</span>
                      </span>
                    )}
                  </div>

                  <h2 className="mt-4 font-display text-base font-bold text-wise-forest">
                    {sc.title}
                  </h2>
                  <p className="mt-1.5 text-sm leading-relaxed text-wise-muted">{sc.detail}</p>
                </button>

                <div className="mt-6 flex items-center gap-2">
                  <button
                    type="button"
                    disabled={runningId !== null}
                    onClick={() => void handleRunScenario(sc.id)}
                    className="inline-flex h-10 flex-1 items-center justify-center gap-2 rounded-full bg-wise-bright px-4 text-sm font-bold text-wise-forest transition-all duration-150 hover:bg-wise-bright-hover active:scale-[0.98] disabled:opacity-50"
                  >
                    <Play className={`h-3.5 w-3.5 ${busy ? "animate-pulse" : ""}`} />
                    <span>{busy ? "Running..." : "Run"}</span>
                  </button>
                  <button
                    type="button"
                    aria-pressed={selected}
                    onClick={() => setSelectedScenarioId(sc.id)}
                    className={`inline-flex h-10 items-center rounded-full border px-3.5 text-xs font-semibold transition-colors ${
                      selected
                        ? "border-wise-forest bg-wise-forest text-white"
                        : "border-wise-border text-wise-forest hover:bg-wise-canvas"
                    }`}
                  >
                    {selected ? "Inspecting" : "Trace"}
                  </button>
                </div>
              </div>
            );
          })}
        </div>

        <ChaosScenarioVisualizer
          scenarioId={selectedScenarioId}
          report={scenarioResults[selectedScenarioId]}
          running={runningId === selectedScenarioId}
          anyRunning={runningId !== null}
          onRun={() => void handleRunScenario(selectedScenarioId)}
          onOpenRawJson={() => setInspectScenarioKey(selectedScenarioId)}
        />
      </section>

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
        {/* Outbox Deliveries */}
        <section className="rounded-3xl border border-wise-border bg-wise-surface p-6 shadow-xs">
          <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
            <div>
              <h2 className="font-display text-lg font-bold text-wise-forest">Outbox Deliveries</h2>
              <p className="text-xs text-wise-muted">Claim-Commit · HTTP outside TX · Fenced updates</p>
            </div>
            <div className="flex flex-wrap gap-2">
              <button
                type="button"
                onClick={() => void handleToggleOutage()}
                className={`inline-flex h-9 items-center gap-1.5 rounded-full px-3.5 text-xs font-bold transition-colors ${
                  outageActive
                    ? "bg-wise-danger text-white"
                    : "border border-wise-border bg-wise-surface text-wise-forest hover:bg-wise-canvas"
                }`}
              >
                <WifiOff className="h-3.5 w-3.5" />
                <span>{outageActive ? "503 Active" : "Inject 503"}</span>
              </button>
              <button
                type="button"
                disabled={pumping}
                onClick={() => void handlePump()}
                className="inline-flex h-9 items-center gap-1.5 rounded-full bg-wise-forest px-3.5 text-xs font-semibold text-white transition-colors hover:bg-wise-forest-soft"
              >
                <RefreshCw className={`h-3.5 w-3.5 ${pumping ? "animate-spin" : ""}`} />
                <span>Pump Outbox</span>
              </button>
            </div>
          </div>

          <div className="max-h-96 divide-y divide-wise-border overflow-y-auto">
            {deliveries.length === 0 ? (
              <div className="py-8 text-center text-sm text-wise-muted">
                No outbox deliveries queued yet.
              </div>
            ) : (
              deliveries.map((d) => (
                <button
                  key={d.id}
                  type="button"
                  onClick={() => setInspectDeliveryId(d.id)}
                  className="group flex w-full items-center justify-between gap-3 py-3 text-left transition-colors hover:bg-wise-canvas/50"
                >
                  <div className="min-w-0">
                    <div className="truncate font-mono text-xs font-semibold text-wise-ink">
                      {d.event_type}
                    </div>
                    <div className="mt-0.5 font-mono text-[11px] text-wise-muted">
                      {shortID(d.outbox_event_id)} · {d.attempt_count}{" "}
                      {d.attempt_count === 1 ? "attempt" : "attempts"}
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    <span
                      className={`rounded-full px-2.5 py-0.5 text-[11px] font-bold ${
                        d.status === "DELIVERED"
                          ? "bg-wise-bright/65 text-wise-forest"
                          : d.status === "FAILED_DLQ"
                            ? "bg-wise-danger-bg text-wise-danger"
                            : "bg-wise-amber-bg text-wise-amber"
                      }`}
                    >
                      {d.status}
                    </span>
                    <ChevronRight className="h-4 w-4 text-wise-muted group-hover:text-wise-forest" />
                  </div>
                </button>
              ))
            )}
          </div>
        </section>

        {/* Receiver Dedup Receipts */}
        <section className="rounded-3xl border border-wise-border bg-wise-surface p-6 shadow-xs">
          <div className="mb-4">
            <h2 className="font-display text-lg font-bold text-wise-forest">
              Verified Receiver Receipts
            </h2>
            <p className="text-xs text-wise-muted">
              HMAC-SHA256 verified envelopes deduplicated via UNIQUE(event_id).
            </p>
          </div>

          <div className="max-h-96 divide-y divide-wise-border overflow-y-auto">
            {receipts.length === 0 ? (
              <div className="py-8 text-center text-sm text-wise-muted">
                No webhook receipts received yet.
              </div>
            ) : (
              receipts.map((r) => (
                <button
                  key={r.id}
                  type="button"
                  onClick={() => setInspectReceiptId(r.id)}
                  className="group flex w-full items-center justify-between gap-3 py-3 text-left transition-colors hover:bg-wise-canvas/50"
                >
                  <div className="min-w-0">
                    <div className="truncate font-mono text-xs font-semibold text-wise-ink">
                      {r.event_type}
                    </div>
                    <div className="mt-0.5 font-mono text-[11px] text-wise-muted">
                      {shortID(r.event_id)} · {formatTimeShort(r.received_at)}
                    </div>
                  </div>
                  <div className="flex shrink-0 items-center gap-2.5">
                    <span className="font-mono text-xs font-bold text-wise-forest tabular-nums">
                      {r.delivery_count}x (1 row)
                    </span>
                    <span
                      className={`rounded-full px-2.5 py-0.5 text-[11px] font-bold ${
                        r.signature_verified
                          ? "bg-wise-bright/65 text-wise-forest"
                          : "bg-wise-danger-bg text-wise-danger"
                      }`}
                    >
                      {r.signature_verified ? "HMAC OK" : "INVALID"}
                    </span>
                  </div>
                </button>
              ))
            )}
          </div>
        </section>
      </div>

      {/* Scenario Report Modal */}
      <OverlayModal
        open={Boolean(inspectScenario)}
        onClose={() => setInspectScenarioKey(null)}
        title={inspectScenario ? inspectScenario.scenario : "Scenario Report"}
        subtitle={inspectScenario?.summary}
        badge={
          inspectScenario && (
            <span className="inline-flex items-center gap-1 rounded-full bg-wise-bright px-2.5 py-0.5 text-xs font-bold text-wise-forest tabular-nums">
              <CheckCircle2 className="h-3.5 w-3.5" /> {inspectScenario.duration_ms}ms
            </span>
          )
        }
      >
        {inspectScenario && (
          <div className="space-y-4">
            <div className="rounded-2xl border border-wise-border bg-wise-canvas/60 p-4 text-sm font-medium text-wise-forest">
              Invariants:{" "}
              {inspectScenario.invariants_passed
                ? `${inspectScenario.invariant_checks}/${inspectScenario.invariant_checks} Passing`
                : "Violation Detected"}
            </div>
            <pre className="max-h-72 overflow-auto rounded-2xl border border-wise-border bg-wise-surface p-4 font-mono text-xs text-wise-ink">
              {JSON.stringify(inspectScenario.metrics, null, 2)}
            </pre>
          </div>
        )}
      </OverlayModal>

      {/* Delivery Detail Modal */}
      <OverlayModal
        open={Boolean(inspectDelivery)}
        onClose={() => setInspectDeliveryId(null)}
        title={inspectDelivery ? inspectDelivery.event_type : "Webhook Delivery"}
        subtitle={inspectDelivery ? inspectDelivery.url : undefined}
        badge={
          inspectDelivery && (
            <span className="rounded-full bg-wise-subtle px-2.5 py-0.5 text-xs font-bold text-wise-forest">
              {inspectDelivery.status}
            </span>
          )
        }
        footer={
          inspectDelivery?.status === "FAILED_DLQ" ? (
            <button
              type="button"
              onClick={() => void handleReplay(inspectDelivery.id)}
              className="inline-flex items-center gap-2 rounded-full bg-wise-bright px-5 py-2 text-xs font-bold text-wise-forest hover:bg-wise-bright-hover"
            >
              <RotateCcw className="h-3.5 w-3.5" />
              <span>Replay Dead-Letter Delivery</span>
            </button>
          ) : undefined
        }
      >
        {inspectDelivery && (
          <div className="space-y-4">
            <div className="space-y-2 rounded-2xl border border-wise-border p-4 text-xs">
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Delivery ID</span>
                <span className="font-mono text-wise-ink">{inspectDelivery.id}</span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Outbox Event ID</span>
                <span className="font-mono text-wise-ink">{inspectDelivery.outbox_event_id}</span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Endpoint ID</span>
                <span className="font-mono text-wise-ink">{inspectDelivery.endpoint_id}</span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">HTTP Code / Attempts</span>
                <span className="font-mono text-wise-ink tabular-nums">
                  {inspectDelivery.last_http_code || "—"} ({inspectDelivery.attempt_count} tries)
                </span>
              </div>
            </div>
            {inspectDelivery.last_error && (
              <div className="rounded-2xl border border-wise-danger/25 bg-wise-danger-bg p-4 font-mono text-xs text-wise-danger">
                {inspectDelivery.last_error}
              </div>
            )}
          </div>
        )}
      </OverlayModal>

      {/* Receipt Payload Modal */}
      <OverlayModal
        open={Boolean(inspectReceipt)}
        onClose={() => setInspectReceiptId(null)}
        title={inspectReceipt ? inspectReceipt.event_type : "Webhook Receipt"}
        subtitle={inspectReceipt ? `Event ID ${inspectReceipt.event_id}` : undefined}
        badge={
          inspectReceipt && (
            <span className="rounded-full bg-wise-bright px-2.5 py-0.5 text-xs font-bold text-wise-forest">
              {inspectReceipt.delivery_count}x delivered (1 row)
            </span>
          )
        }
      >
        {inspectReceipt && (
          <pre className="max-h-80 overflow-auto rounded-2xl border border-wise-border bg-wise-canvas/60 p-4 font-mono text-xs text-wise-ink">
            {JSON.stringify(inspectReceipt.payload, null, 2)}
          </pre>
        )}
      </OverlayModal>
    </div>
  );
}
