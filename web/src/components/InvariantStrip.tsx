"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  ShieldCheck,
  ShieldAlert,
  RefreshCw,
  ChevronDown,
  ArrowRightLeft,
  Flame,
  Layers,
  Webhook,
  CheckCircle2,
  Loader2,
} from "lucide-react";
import { api, type CardDTO, type InvariantAuditReport, type ScenarioReportDTO } from "@/lib/api";
import { formatMinorUnits, formatTimeShort } from "@/lib/format";
import { BrandLogo } from "@/components/ui/BrandLogo";
import { OverlayModal } from "@/components/ui/OverlayModal";
import { Tooltip } from "@/components/ui/Tooltip";

export type ActiveTab = "treasury" | "ledger" | "clearing" | "chaos";

interface InvariantStripProps {
  activeTab: ActiveTab;
  onTabChange: (tab: ActiveTab) => void;
  report: InvariantAuditReport | null;
  apiError: string | null;
  verifying: boolean;
  onVerify: () => Promise<void>;
  drawerOpen: boolean;
  onToggleDrawer: () => void;
  cards: CardDTO[];
  onRefreshAll: () => Promise<void>;
  onScenarioResult: (rep: ScenarioReportDTO) => void;
  onBanner: (msg: string, tone?: "ok" | "error") => void;
}

const TABS: { id: ActiveTab; label: string }[] = [
  { id: "treasury", label: "Accounts" },
  { id: "ledger", label: "Activity" },
  { id: "clearing", label: "Settlement" },
  { id: "chaos", label: "Chaos Lab" },
];

export function InvariantStrip({
  activeTab,
  onTabChange,
  report,
  apiError,
  verifying,
  onVerify,
  drawerOpen,
  onToggleDrawer,
  cards,
  onRefreshAll,
  onScenarioResult,
  onBanner,
}: InvariantStripProps) {
  const [refreshing, setRefreshing] = useState(false);
  const [demoOpen, setDemoOpen] = useState(false);
  const [runningStep, setRunningStep] = useState<number | null>(null);
  const demoWrapRef = useRef<HTMLDivElement | null>(null);
  const demoMenuRef = useRef<HTMLDivElement | null>(null);
  const demoCloseTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  const getDropdownCloseMs = () => {
    if (typeof window === "undefined") return 150;
    const raw = getComputedStyle(document.documentElement).getPropertyValue("--dropdown-close-dur");
    const parsed = parseFloat(raw);
    return Number.isFinite(parsed) ? parsed : 150;
  };

  const openDemoMenu = useCallback(() => {
    if (demoCloseTimer.current) {
      clearTimeout(demoCloseTimer.current);
      demoCloseTimer.current = null;
    }
    const el = demoMenuRef.current;
    if (el) {
      el.classList.remove("is-closing");
      el.classList.add("is-open");
    }
    setDemoOpen(true);
  }, []);

  const closeDemoMenu = useCallback(() => {
    const el = demoMenuRef.current;
    if (el) {
      el.classList.remove("is-open");
      el.classList.add("is-closing");
      if (demoCloseTimer.current) clearTimeout(demoCloseTimer.current);
      demoCloseTimer.current = setTimeout(() => {
        el.classList.remove("is-closing");
        demoCloseTimer.current = null;
      }, getDropdownCloseMs());
    }
    setDemoOpen(false);
  }, []);

  useEffect(() => {
    const el = demoMenuRef.current;
    if (el) {
      el.inert = !demoOpen;
    }
  }, [demoOpen]);

  useEffect(() => {
    return () => {
      if (demoCloseTimer.current) clearTimeout(demoCloseTimer.current);
    };
  }, []);

  useEffect(() => {
    if (!demoOpen) return;
    const handlePointerDown = (e: MouseEvent) => {
      if (demoWrapRef.current && !demoWrapRef.current.contains(e.target as Node)) {
        closeDemoMenu();
      }
    };
    const handleKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") closeDemoMenu();
    };
    document.addEventListener("mousedown", handlePointerDown);
    document.addEventListener("keydown", handleKey);
    return () => {
      document.removeEventListener("mousedown", handlePointerDown);
      document.removeEventListener("keydown", handleKey);
    };
  }, [demoOpen, closeDemoMenu]);

  const handleVerifyClick = async () => {
    setRefreshing(true);
    try {
      await onVerify();
    } finally {
      setRefreshing(false);
    }
  };

  const runDemoStep = async (step: number, fn: () => Promise<void>) => {
    setRunningStep(step);
    try {
      await fn();
      await onRefreshAll();
      closeDemoMenu();
    } catch (err) {
      onBanner(err instanceof Error ? err.message : "Demo flow failed", "error");
    } finally {
      setRunningStep(null);
    }
  };

  const demoSteps = [
    {
      num: 1,
      title: "Live FX Swipe",
      desc: "Authorize EUR purchase with Auto-FX & volatility buffer",
      icon: ArrowRightLeft,
      action: () =>
        runDemoStep(1, async () => {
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
          onTabChange("treasury");
          onBanner(
            `FX payment ${res.decision.toLowerCase()} · Hold ${formatMinorUnits(res.hold_amount_minor, res.funding_currency || "USD")} (${res.duration_ms}ms)`,
          );
        }),
    },
    {
      num: 2,
      title: "200x Double-Spend",
      desc: "Race 200 concurrent swipes against a single pocket",
      icon: Flame,
      action: () =>
        runDemoStep(2, async () => {
          const rep = await api.runScenario("double-spend-storm");
          onScenarioResult(rep);
          onTabChange("chaos");
          onBanner(`Double-Spend Storm passed in ${rep.duration_ms}ms · ${rep.summary}`);
        }),
    },
    {
      num: 3,
      title: "Clearing + 3-Way Recon",
      desc: "Simulate batch crash, resume, and clear suspense",
      icon: Layers,
      action: () =>
        runDemoStep(3, async () => {
          const rep = await api.runScenario("clearing-crash-3way");
          onScenarioResult(rep);
          onTabChange("clearing");
          onBanner(`Clearing & 3-Way Recon completed · ${rep.summary}`);
        }),
    },
    {
      num: 4,
      title: "Webhook Crash Dedup",
      desc: "Worker crash recovery + DLQ replay deduplication",
      icon: Webhook,
      action: () =>
        runDemoStep(4, async () => {
          const rep = await api.runScenario("webhook-crash-dedup");
          onScenarioResult(rep);
          onTabChange("chaos");
          onBanner(`Webhook Crash Dedup verified · ${rep.summary}`);
        }),
    },
    {
      num: 5,
      title: "Verify 6/6 Proof",
      desc: "Execute REPEATABLE READ SQL snapshot check",
      icon: CheckCircle2,
      action: () =>
        runDemoStep(5, async () => {
          const audit = await api.verifyInvariants();
          if (!drawerOpen) onToggleDrawer();
          onBanner(
            `SQL Snapshot verified: ${audit.checks.filter((c) => c.passed).length}/${audit.total_checks} checks passed (${audit.duration_ms}ms)`,
          );
        }),
    },
  ];

  const checks = Array.isArray(report?.checks) ? report.checks : [];
  const passedCount = checks.filter((c) => c.passed).length;
  const totalCount = report?.total_checks ?? 6;
  const isHealthy = Boolean(report?.passed) && !apiError;

  return (
    <>
      <header className="sticky top-0 z-30 border-b border-wise-border/80 bg-white">
        <div className="mx-auto flex h-16 max-w-6xl items-center justify-between gap-4 px-5 sm:h-[72px] sm:px-8">
          <div className="flex items-center gap-8">
            <BrandLogo />

            <nav className="hidden items-center gap-1 md:flex" aria-label="Workspace sections">
              {TABS.map((t) => {
                const active = activeTab === t.id;
                return (
                  <button
                    key={t.id}
                    type="button"
                    onClick={() => onTabChange(t.id)}
                    className={`whitespace-nowrap rounded-full px-4 py-2 text-sm font-semibold transition-all duration-150 active:scale-[0.98] ${
                      active
                        ? "bg-wise-forest text-white shadow-xs"
                        : "text-wise-muted hover:bg-wise-canvas hover:text-wise-forest"
                    }`}
                  >
                    {t.label}
                  </button>
                );
              })}
            </nav>
          </div>

          <div className="flex shrink-0 items-center gap-2.5">
            <div ref={demoWrapRef} className="relative">
              <button
                type="button"
                aria-label="Demo flows"
                aria-expanded={demoOpen}
                onClick={() => (demoOpen ? closeDemoMenu() : openDemoMenu())}
                className="inline-flex h-10 items-center gap-1.5 rounded-full border border-wise-border bg-wise-surface px-3 text-xs font-semibold text-wise-forest transition-colors hover:bg-wise-canvas active:scale-[0.98] sm:gap-2 sm:px-4 sm:text-sm"
              >
                <span className="whitespace-nowrap">
                  Demo<span className="hidden sm:inline"> flows</span>
                </span>
                <ChevronDown
                  className={`h-3.5 w-3.5 text-wise-muted transition-transform duration-200 ${
                    demoOpen ? "rotate-180" : ""
                  }`}
                />
              </button>

              <div
                ref={demoMenuRef}
                data-origin="top-right"
                aria-hidden={!demoOpen}
                className="t-dropdown absolute right-0 top-[calc(100%+8px)] z-50 w-80 rounded-2xl border border-wise-border bg-wise-surface p-2 shadow-xl shadow-wise-forest/10"
              >
                <div className="px-3 py-2 text-xs font-semibold uppercase tracking-wider text-wise-muted">
                  Interactive Scenarios
                </div>
                <div className="space-y-1">
                  {demoSteps.map((s) => {
                    const Icon = s.icon;
                    const busy = runningStep === s.num;
                    return (
                      <button
                        key={s.num}
                        type="button"
                        tabIndex={demoOpen ? 0 : -1}
                        disabled={runningStep !== null}
                        onClick={() => void s.action()}
                        className="flex w-full items-start gap-3 rounded-xl px-3 py-2.5 text-left transition-colors hover:bg-wise-canvas disabled:opacity-50"
                      >
                        <span className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-wise-subtle text-wise-forest">
                          {busy ? (
                            <Loader2 className="h-4 w-4 animate-spin" />
                          ) : (
                            <Icon className="h-4 w-4" />
                          )}
                        </span>
                        <div className="min-w-0">
                          <div className="text-sm font-semibold text-wise-ink">{s.title}</div>
                          <div className="text-xs leading-snug text-wise-muted">{s.desc}</div>
                        </div>
                      </button>
                    );
                  })}
                </div>
              </div>
            </div>

            <Tooltip content="REPEATABLE READ snapshot · Click for SQL proof" align="right">
              <button
                type="button"
                onClick={onToggleDrawer}
                className={`inline-flex h-10 items-center gap-2 whitespace-nowrap rounded-full px-4 text-sm font-bold transition-all duration-150 active:scale-[0.98] ${
                  isHealthy
                    ? "bg-wise-bright text-wise-forest hover:bg-wise-bright-hover"
                    : "border border-wise-danger/30 bg-wise-danger-bg text-wise-danger"
                }`}
              >
                {isHealthy ? (
                  <ShieldCheck className="h-4 w-4 shrink-0" />
                ) : (
                  <ShieldAlert className="h-4 w-4 shrink-0" />
                )}
                <span className="tabular-nums">
                  {apiError
                    ? "Offline"
                    : report?.passed
                      ? `${passedCount}/${totalCount} Verified`
                      : `${passedCount}/${totalCount} Alert`}
                </span>
              </button>
            </Tooltip>
          </div>
        </div>

        <div className="flex gap-1 overflow-x-auto border-t border-wise-border px-5 py-2 md:hidden">
          {TABS.map((t) => {
            const active = activeTab === t.id;
            return (
              <button
                key={t.id}
                type="button"
                onClick={() => onTabChange(t.id)}
                className={`shrink-0 rounded-full px-3.5 py-1.5 text-xs font-semibold ${
                  active ? "bg-wise-forest text-white" : "text-wise-muted hover:bg-wise-canvas"
                }`}
              >
                {t.label}
              </button>
            );
          })}
        </div>
      </header>

      <OverlayModal
        open={drawerOpen}
        onClose={onToggleDrawer}
        title="SQL Invariant Proof"
        subtitle="Executed inside a single PostgreSQL REPEATABLE READ READ ONLY snapshot so live traffic cannot cause phantom cross-table drift."
        badge={
          <span
            className={`rounded-full px-2.5 py-0.5 text-xs font-bold tabular-nums ${
              isHealthy ? "bg-wise-bright text-wise-forest" : "bg-wise-danger-bg text-wise-danger"
            }`}
          >
            {apiError ? "API Offline" : `${passedCount}/${totalCount} Passing`}
          </span>
        }
        maxWidthClass="max-w-3xl"
        footer={
          <div className="flex w-full flex-wrap items-center justify-between gap-3">
            <span className="font-mono text-xs text-wise-muted tabular-nums">
              {report
                ? `Last verified ${formatTimeShort(report.verified_at)} · ${report.duration_ms}ms`
                : "Awaiting verification"}
            </span>
            <button
              type="button"
              disabled={verifying || refreshing}
              onClick={() => void handleVerifyClick()}
              className="inline-flex h-10 items-center gap-2 rounded-full bg-wise-bright px-5 text-sm font-bold text-wise-forest transition-colors hover:bg-wise-bright-hover disabled:opacity-50"
            >
              <RefreshCw className={`h-4 w-4 ${verifying || refreshing ? "animate-spin" : ""}`} />
              <span>{verifying || refreshing ? "Auditing..." : "Re-run Audit"}</span>
            </button>
          </div>
        }
      >
        {apiError ? (
          <div className="rounded-2xl border border-wise-danger/30 bg-wise-danger-bg p-4 text-sm text-wise-danger">
            Could not reach the Clearline API ({apiError}). Make sure the backend server is running on port 8080.
          </div>
        ) : (
          <div className="grid gap-3.5 sm:grid-cols-2">
            {checks.map((c) => (
              <div
                key={c.id}
                className={`rounded-2xl border p-4 ${
                  c.passed ? "border-wise-border bg-wise-canvas/50" : "border-wise-danger bg-wise-danger-bg"
                }`}
              >
                <div className="flex items-start justify-between gap-3">
                  <span className="font-display text-sm font-bold text-wise-forest">{c.name}</span>
                  <span
                    className={`shrink-0 whitespace-nowrap rounded-full px-2.5 py-0.5 font-mono text-[11px] font-bold tabular-nums ${
                      c.passed ? "bg-wise-bright text-wise-forest" : "bg-wise-danger text-white"
                    }`}
                  >
                    {c.passed ? "PASS (0)" : `FAIL (${c.violations})`}
                  </span>
                </div>
                <p className="mt-2 text-xs leading-relaxed text-wise-muted">{c.detail}</p>
              </div>
            ))}
          </div>
        )}
      </OverlayModal>
    </>
  );
}
