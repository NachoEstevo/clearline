"use client";

import React, { useState } from "react";
import { ShieldCheck, ShieldAlert, ChevronDown, ChevronUp, RefreshCw, Activity } from "lucide-react";
import type { InvariantAuditReport } from "@/lib/api";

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
}

const TABS: { id: ActiveTab; label: string }[] = [
  { id: "treasury", label: "Treasury & POS" },
  { id: "ledger", label: "Ledger & Trace" },
  { id: "clearing", label: "Clearing & Recon" },
  { id: "chaos", label: "Chaos Lab & Outbox" },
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
}: InvariantStripProps) {
  const [refreshing, setRefreshing] = useState(false);

  const handleVerifyClick = async (e: React.MouseEvent) => {
    e.stopPropagation();
    setRefreshing(true);
    try {
      await onVerify();
    } finally {
      setRefreshing(false);
    }
  };

  const checks = Array.isArray(report?.checks) ? report.checks : [];
  const passedCount = checks.filter((c) => c.passed).length;
  const totalCount = report?.total_checks ?? 6;
  const isHealthy = Boolean(report?.passed) && !apiError;

  return (
    <header className="sticky top-0 z-30 border-b border-wise-border bg-wise-surface">
      <div className="mx-auto flex max-w-7xl flex-wrap items-center justify-between gap-4 px-4 py-3 sm:px-6">
        <div className="flex items-center gap-6">
          <div className="flex items-center gap-2.5">
            <div className="flex h-9 w-9 items-center justify-center rounded-xl bg-wise-forest text-wise-bright">
              <Activity className="h-5 w-5" />
            </div>
            <div>
              <div className="flex items-center gap-2">
                <span className="font-display text-lg font-extrabold tracking-tight text-wise-forest">
                  clearline
                </span>
                <span className="rounded-full bg-wise-subtle px-2 py-0.5 font-mono text-[11px] font-semibold text-wise-forest">
                  PG16 CORE
                </span>
              </div>
              <p className="text-xs text-wise-muted">Acme Global Treasury & Card Issuing</p>
            </div>
          </div>

          <nav className="hidden items-center gap-1 md:flex" aria-label="Workspace sections">
            {TABS.map((t) => {
              const active = activeTab === t.id;
              return (
                <button
                  key={t.id}
                  type="button"
                  onClick={() => onTabChange(t.id)}
                  className={`rounded-full px-3.5 py-1.5 text-sm font-semibold transition-colors ${
                    active
                      ? "bg-wise-forest text-white"
                      : "text-wise-muted hover:bg-wise-subtle hover:text-wise-forest"
                  }`}
                >
                  {t.label}
                </button>
              );
            })}
          </nav>
        </div>

        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={onToggleDrawer}
            className={`flex items-center gap-2 rounded-full border px-3.5 py-1.5 text-xs font-bold transition-colors ${
              isHealthy
                ? "border-wise-bright bg-wise-bright text-wise-forest hover:bg-wise-bright-hover"
                : "border-wise-danger bg-wise-danger-bg text-wise-danger"
            }`}
          >
            {isHealthy ? (
              <ShieldCheck className="h-4 w-4 shrink-0" />
            ) : (
              <ShieldAlert className="h-4 w-4 shrink-0" />
            )}
            <span className="font-mono tabular-nums">
              {apiError
                ? "API OFFLINE"
                : `INVARIANTS ${passedCount}/${totalCount} ${report?.passed ? "PASSING" : "VIOLATION"} (${report?.duration_ms ?? 0}ms)`}
            </span>
            {drawerOpen ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
          </button>

          <button
            type="button"
            onClick={handleVerifyClick}
            disabled={verifying || refreshing}
            title="Execute REPEATABLE READ snapshot verification"
            className="inline-flex items-center gap-1.5 rounded-full border border-wise-border bg-wise-surface px-3 py-1.5 text-xs font-semibold text-wise-forest hover:bg-wise-subtle disabled:opacity-50"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${verifying || refreshing ? "animate-spin" : ""}`} />
            <span>Audit</span>
          </button>
        </div>
      </div>

      <div className="flex gap-1 overflow-x-auto border-t border-wise-border px-4 py-2 md:hidden">
        {TABS.map((t) => {
          const active = activeTab === t.id;
          return (
            <button
              key={t.id}
              type="button"
              onClick={() => onTabChange(t.id)}
              className={`shrink-0 rounded-full px-3 py-1 text-xs font-semibold ${
                active ? "bg-wise-forest text-white" : "text-wise-muted hover:bg-wise-subtle"
              }`}
            >
              {t.label}
            </button>
          );
        })}
      </div>

      {drawerOpen && (
        <div className="border-t border-wise-border bg-wise-canvas px-4 py-4 sm:px-6">
          <div className="mx-auto max-w-7xl">
            <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
              <div>
                <h2 className="font-display text-sm font-bold text-wise-forest">
                  REPEATABLE READ READ ONLY SQL Proof Snapshot
                </h2>
                <p className="text-xs text-wise-muted">
                  All 6 invariants execute inside a single consistent PostgreSQL snapshot so live writes never induce phantom cross-table drift.
                </p>
              </div>
              {report && (
                <span className="font-mono text-xs text-wise-muted tabular-nums">
                  verified_at: {report.verified_at}
                </span>
              )}
            </div>

            {apiError ? (
              <div className="rounded-xl border border-wise-danger bg-wise-danger-bg p-3 text-xs text-wise-danger">
                Could not reach Clearline API ({apiError}). Start <code className="font-mono">go run ./cmd/issuer api</code>.
              </div>
            ) : (
              <div className="grid gap-2.5 sm:grid-cols-2 lg:grid-cols-3">
                {(report?.checks || []).map((c) => (
                  <div
                    key={c.id}
                    className={`rounded-xl border p-3 ${
                      c.passed
                        ? "border-wise-border bg-wise-surface"
                        : "border-wise-danger bg-wise-danger-bg"
                    }`}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-xs font-bold text-wise-forest">{c.name}</span>
                      <span
                        className={`rounded-full px-2 py-0.5 font-mono text-[11px] font-bold tabular-nums ${
                          c.passed
                            ? "bg-wise-bright text-wise-forest"
                            : "bg-wise-danger text-white"
                        }`}
                      >
                        {c.passed ? "PASS (0)" : `FAIL (${c.violations})`}
                      </span>
                    </div>
                    <p className="mt-1.5 text-xs leading-relaxed text-wise-muted">{c.detail}</p>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}
    </header>
  );
}
