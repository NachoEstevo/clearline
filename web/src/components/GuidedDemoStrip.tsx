"use client";

import React, { useState } from "react";
import { Play, Loader2, CheckCircle2 } from "lucide-react";
import { api, type CardDTO } from "@/lib/api";
import type { ActiveTab } from "./InvariantStrip";

interface GuidedDemoStripProps {
  cards: CardDTO[];
  onSwitchTab: (tab: ActiveTab) => void;
  onOpenProofDrawer: () => void;
  onRefreshAll: () => Promise<void>;
  onBanner: (msg: string, tone?: "ok" | "error") => void;
}

export function GuidedDemoStrip({
  cards,
  onSwitchTab,
  onOpenProofDrawer,
  onRefreshAll,
  onBanner,
}: GuidedDemoStripProps) {
  const [runningStep, setRunningStep] = useState<number | null>(null);

  const runStep = async (step: number, fn: () => Promise<void>) => {
    setRunningStep(step);
    try {
      await fn();
      await onRefreshAll();
    } catch (err) {
      onBanner(err instanceof Error ? err.message : "Demo step failed", "error");
    } finally {
      setRunningStep(null);
    }
  };

  const steps = [
    {
      num: 1,
      label: "1. Live FX Swipe",
      action: () =>
        runStep(1, async () => {
          const card = cards.find((c) => c.status === "ACTIVE") || cards[0];
          if (!card) throw new Error("No seeded cards available yet");
          const suffix = Math.random().toString(36).slice(2, 8);
          const res = await api.authorize(`demo-fx-${suffix}`, {
            network: "VISA",
            network_auth_id: `vis-demo-${suffix}`,
            card_id: card.id,
            merchant_id: "mrc_sncf_paris",
            mcc: "4112",
            merchant_country: "FR",
            merchant_amount_minor: "5000",
            merchant_currency: "EUR",
          });
          onSwitchTab("treasury");
          onBanner(
            `FX Auth ${res.decision} (${res.status}): hold ${res.hold_amount_minor} ${res.funding_currency} including volatility buffer (${res.duration_ms}ms)`,
          );
        }),
    },
    {
      num: 2,
      label: "2. 200x Double-Spend",
      action: () =>
        runStep(2, async () => {
          const rep = await api.runScenario("double-spend-storm");
          onSwitchTab("chaos");
          onBanner(`Double-Spend Storm: ${rep.summary} (${rep.duration_ms}ms)`);
        }),
    },
    {
      num: 3,
      label: "3. Clearing + 3-Way Recon",
      action: () =>
        runStep(3, async () => {
          const rep = await api.runScenario("clearing-crash-3way");
          onSwitchTab("clearing");
          onBanner(`Clearing Crash/Resume + 3-Way Recon: ${rep.summary}`);
        }),
    },
    {
      num: 4,
      label: "4. Webhook Crash Dedup",
      action: () =>
        runStep(4, async () => {
          const rep = await api.runScenario("webhook-crash-dedup");
          onSwitchTab("chaos");
          onBanner(`Outbox Crash Dedup: ${rep.summary}`);
        }),
    },
    {
      num: 5,
      label: "5. Verify 6/6 Proof",
      action: () =>
        runStep(5, async () => {
          const audit = await api.verifyInvariants();
          onOpenProofDrawer();
          onBanner(
            `REPEATABLE READ Snapshot Verified: ${audit.checks.filter((c) => c.passed).length}/${audit.total_checks} passed in ${audit.duration_ms}ms`,
          );
        }),
    },
  ];

  return (
    <div className="border-b border-wise-border bg-wise-forest text-white">
      <div className="mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-3 px-4 py-2.5 sm:px-6">
        <div className="flex items-center gap-2 text-xs">
          <span className="rounded-full bg-wise-bright px-2 py-0.5 font-mono text-[10px] font-extrabold uppercase tracking-wider text-wise-forest">
            GUIDED DEMO
          </span>
          <span className="text-white/80">One-click live flows against Acme Global Treasury</span>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          {steps.map((s) => {
            const busy = runningStep === s.num;
            return (
              <button
                key={s.num}
                type="button"
                disabled={runningStep !== null}
                onClick={s.action}
                className="inline-flex items-center gap-1.5 rounded-full bg-white/10 px-3 py-1 text-xs font-semibold text-white transition-colors hover:bg-wise-bright hover:text-wise-forest disabled:opacity-50"
              >
                {busy ? (
                  <Loader2 className="h-3 w-3 animate-spin" />
                ) : s.num === 5 ? (
                  <CheckCircle2 className="h-3 w-3" />
                ) : (
                  <Play className="h-3 w-3" />
                )}
                <span>{s.label}</span>
              </button>
            );
          })}
        </div>
      </div>
    </div>
  );
}
