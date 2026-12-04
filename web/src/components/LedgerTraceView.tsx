"use client";

import React, { useState } from "react";
import { RotateCcw, FastForward, Lock, Play, ChevronRight, ArrowUpRight, BookOpen } from "lucide-react";
import { api, type AuthorizationItem, type LedgerTransactionDTO } from "@/lib/api";
import {
  formatMinorUnits,
  formatRelativeOrShort,
  formatScaledRate,
  formatTimeShort,
  shortID,
} from "@/lib/format";
import { OverlayModal } from "@/components/ui/OverlayModal";

interface LedgerTraceViewProps {
  authorizations: AuthorizationItem[];
  transactions: LedgerTransactionDTO[];
  onRefresh: () => Promise<void>;
  onNotify: (msg: string, tone?: "ok" | "error") => void;
}

export function LedgerTraceView({
  authorizations,
  transactions,
  onRefresh,
  onNotify,
}: LedgerTraceViewProps) {
  const [subTab, setSubTab] = useState<"holds" | "journals">("holds");
  const [busyId, setBusyId] = useState<string | null>(null);
  const [sweeping, setSweeping] = useState(false);

  const [inspectAuthId, setInspectAuthId] = useState<string | null>(null);
  const [inspectTxId, setInspectTxId] = useState<string | null>(null);

  const inspectAuth = authorizations.find((a) => a.id === inspectAuthId) ?? null;
  const inspectTx = transactions.find((t) => t.id === inspectTxId) ?? null;

  const handleReverse = async (authId: string) => {
    setBusyId(authId);
    try {
      const res = await api.reverseAuth(authId);
      await onRefresh();
      onNotify(`Hold reversed · ${shortID(authId)} released ${res.released_minor}`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Reversal failed", "error");
    } finally {
      setBusyId(null);
    }
  };

  const handleFastForward = async (authId: string) => {
    setBusyId(authId);
    try {
      await api.fastForwardExpiry(authId);
      await onRefresh();
      onNotify(`Marked ${shortID(authId)} expired · run Sweeper to release pending hold`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Fast-forward failed", "error");
    } finally {
      setBusyId(null);
    }
  };

  const handleExpireSweep = async () => {
    setSweeping(true);
    try {
      const res = await api.expireHolds();
      await onRefresh();
      onNotify(`Sweeper released ${res.expired_count} expired hold(s)`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Expiry sweep failed", "error");
    } finally {
      setSweeping(false);
    }
  };

  return (
    <div className="space-y-8">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="font-display text-3xl font-extrabold tracking-tight text-wise-forest">
            Activity
          </h1>
          <p className="mt-1 text-sm text-wise-muted">
            Inspect live card holds and immutable double-entry ledger journals.
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-3">
          <div className="inline-flex rounded-full border border-wise-border bg-wise-surface p-1">
            <button
              type="button"
              onClick={() => setSubTab("holds")}
              className={`rounded-full px-4 py-1.5 text-xs font-bold transition-colors ${
                subTab === "holds" ? "bg-wise-forest text-white" : "text-wise-muted hover:text-wise-forest"
              }`}
            >
              Card Holds ({authorizations.length})
            </button>
            <button
              type="button"
              onClick={() => setSubTab("journals")}
              className={`rounded-full px-4 py-1.5 text-xs font-bold transition-colors ${
                subTab === "journals"
                  ? "bg-wise-forest text-white"
                  : "text-wise-muted hover:text-wise-forest"
              }`}
            >
              Sealed Journals ({transactions.length})
            </button>
          </div>

          {subTab === "holds" && (
            <button
              type="button"
              disabled={sweeping}
              onClick={() => void handleExpireSweep()}
              className="inline-flex h-10 items-center gap-2 rounded-full bg-wise-bright px-4 text-xs font-bold text-wise-forest transition-colors hover:bg-wise-bright-hover disabled:opacity-50"
            >
              <Play className="h-3.5 w-3.5" />
              <span>{sweeping ? "Sweeping..." : "Sweep expired holds"}</span>
            </button>
          )}
        </div>
      </div>

      {subTab === "holds" ? (
        <section className="rounded-3xl border border-wise-border bg-wise-surface shadow-xs">
          {authorizations.length === 0 ? (
            <div className="p-10 text-center text-sm text-wise-muted">
              No card authorizations recorded yet. Simulate a payment on the Accounts tab.
            </div>
          ) : (
            <div className="divide-y divide-wise-border">
              {authorizations.map((a) => {
                const isHeld = a.status === "AUTHORIZED" || a.status === "PARTIALLY_CAPTURED";
                const isDeclined = a.status === "DECLINED";
                return (
                  <button
                    key={a.id}
                    type="button"
                    onClick={() => setInspectAuthId(a.id)}
                    className="group flex w-full items-center justify-between gap-4 px-6 py-4 text-left transition-colors first:rounded-t-3xl last:rounded-b-3xl hover:bg-wise-canvas/60"
                  >
                    <div className="flex min-w-0 items-center gap-4">
                      <span
                        className={`flex h-10 w-10 shrink-0 items-center justify-center rounded-full ${
                          isDeclined
                            ? "bg-wise-danger-bg text-wise-danger"
                            : isHeld
                              ? "bg-wise-amber-bg text-wise-amber"
                              : "bg-wise-subtle text-wise-forest"
                        }`}
                      >
                        <ArrowUpRight className="h-4 w-4" />
                      </span>
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="truncate font-semibold text-wise-ink">{a.merchant_id}</span>
                          <span
                            className={`rounded-full px-2.5 py-0.5 text-[11px] font-bold ${
                              isHeld
                                ? "bg-wise-amber-bg text-wise-amber"
                                : isDeclined
                                  ? "bg-wise-danger-bg text-wise-danger"
                                  : "bg-wise-subtle text-wise-forest"
                            }`}
                          >
                            {a.status}
                          </span>
                        </div>
                        <div className="mt-0.5 text-xs text-wise-muted">
                          MCC {a.mcc} · {a.merchant_country} · {formatRelativeOrShort(a.created_at)}
                        </div>
                      </div>
                    </div>

                    <div className="flex shrink-0 items-center gap-4">
                      <div className="text-right">
                        <div className="font-display text-base font-bold text-wise-ink tabular-nums">
                          {formatMinorUnits(a.merchant_amount_minor, a.merchant_currency)}
                        </div>
                        {BigInt(a.remaining_hold_amount_minor || "0") > BigInt(0) && (
                          <div className="text-xs font-medium text-wise-amber tabular-nums">
                            {formatMinorUnits(
                              a.remaining_hold_amount_minor,
                              a.funding_currency || a.merchant_currency,
                            )}{" "}
                            held
                          </div>
                        )}
                      </div>
                      <ChevronRight className="h-4 w-4 text-wise-muted transition-transform duration-150 group-hover:translate-x-0.5 group-hover:text-wise-forest" />
                    </div>
                  </button>
                );
              })}
            </div>
          )}
        </section>
      ) : (
        <section className="rounded-3xl border border-wise-border bg-wise-surface shadow-xs">
          {transactions.length === 0 ? (
            <div className="p-10 text-center text-sm text-wise-muted">
              No sealed ledger journals posted yet.
            </div>
          ) : (
            <div className="divide-y divide-wise-border">
              {transactions.map((tx) => (
                <button
                  key={tx.id}
                  type="button"
                  onClick={() => setInspectTxId(tx.id)}
                  className="group flex w-full items-center justify-between gap-4 px-6 py-4 text-left transition-colors first:rounded-t-3xl last:rounded-b-3xl hover:bg-wise-canvas/60"
                >
                  <div className="flex min-w-0 items-center gap-4">
                    <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-full bg-wise-subtle text-wise-forest">
                      <BookOpen className="h-4 w-4" />
                    </span>
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-semibold text-wise-ink">{tx.transaction_type}</span>
                        {tx.sealed && (
                          <span className="inline-flex items-center gap-1 rounded-full bg-wise-bright/65 px-2 py-0.5 text-[11px] font-bold text-wise-forest">
                            <Lock className="h-3 w-3" /> Sealed
                          </span>
                        )}
                        {tx.reverses_transaction_id && (
                          <span className="rounded-full bg-wise-amber-bg px-2 py-0.5 text-[11px] font-semibold text-wise-amber">
                            Reversal
                          </span>
                        )}
                      </div>
                      <div className="mt-0.5 truncate text-xs text-wise-muted">
                        {tx.reference_type}:{tx.reference_id} · {tx.legs.length} legs ·{" "}
                        {formatRelativeOrShort(tx.posted_at)}
                      </div>
                    </div>
                  </div>

                  <div className="flex shrink-0 items-center gap-3">
                    <span className="hidden font-mono text-xs text-wise-muted sm:inline">
                      {shortID(tx.id)}
                    </span>
                    <ChevronRight className="h-4 w-4 text-wise-muted transition-transform duration-150 group-hover:translate-x-0.5 group-hover:text-wise-forest" />
                  </div>
                </button>
              ))}
            </div>
          )}
        </section>
      )}

      {/* Hold Detail & Lifecycle Modal */}
      <OverlayModal
        open={Boolean(inspectAuth)}
        onClose={() => setInspectAuthId(null)}
        title={inspectAuth ? inspectAuth.merchant_id : "Authorization Hold"}
        subtitle={inspectAuth ? `Network Auth ${inspectAuth.network_auth_id}` : undefined}
        badge={
          inspectAuth && (
            <span className="rounded-full bg-wise-subtle px-2.5 py-0.5 text-xs font-bold text-wise-forest">
              {inspectAuth.status}
            </span>
          )
        }
        footer={
          inspectAuth &&
          (inspectAuth.status === "AUTHORIZED" || inspectAuth.status === "PARTIALLY_CAPTURED") ? (
            <div className="flex flex-wrap items-center gap-2.5">
              <button
                type="button"
                disabled={busyId === inspectAuth.id}
                onClick={() => void handleFastForward(inspectAuth.id)}
                className="inline-flex items-center gap-1.5 rounded-full border border-wise-border bg-wise-surface px-4 py-2 text-xs font-semibold text-wise-forest hover:bg-wise-subtle disabled:opacity-50"
              >
                <FastForward className="h-3.5 w-3.5" />
                <span>Fast-Forward Expiry</span>
              </button>
              <button
                type="button"
                disabled={busyId === inspectAuth.id}
                onClick={() => void handleReverse(inspectAuth.id)}
                className="inline-flex items-center gap-1.5 rounded-full bg-wise-bright px-5 py-2 text-xs font-bold text-wise-forest hover:bg-wise-bright-hover disabled:opacity-50"
              >
                <RotateCcw className="h-3.5 w-3.5" />
                <span>Reverse Hold</span>
              </button>
            </div>
          ) : undefined
        }
      >
        {inspectAuth && (
          <div className="space-y-5">
            <dl className="grid grid-cols-2 gap-4 text-sm">
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Merchant Amount</dt>
                <dd className="mt-1 font-mono text-lg font-bold text-wise-ink tabular-nums">
                  {formatMinorUnits(inspectAuth.merchant_amount_minor, inspectAuth.merchant_currency)}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Remaining Hold</dt>
                <dd className="mt-1 font-mono text-lg font-bold text-wise-forest tabular-nums">
                  {formatMinorUnits(
                    inspectAuth.remaining_hold_amount_minor,
                    inspectAuth.funding_currency || inspectAuth.merchant_currency,
                  )}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">FX Rate</dt>
                <dd className="mt-1 font-mono font-semibold text-wise-ink tabular-nums">
                  {formatScaledRate(inspectAuth.customer_rate_scaled)}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">2% Vol Buffer</dt>
                <dd className="mt-1 font-mono font-semibold text-wise-amber tabular-nums">
                  {formatMinorUnits(
                    inspectAuth.volatility_buffer_minor,
                    inspectAuth.funding_currency || inspectAuth.merchant_currency,
                  )}
                </dd>
              </div>
            </dl>

            <div className="space-y-2 rounded-2xl border border-wise-border p-4 text-xs">
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Authorization ID</span>
                <span className="font-mono text-wise-ink">{inspectAuth.id}</span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">MCC / Country</span>
                <span className="font-mono text-wise-ink">
                  {inspectAuth.mcc} · {inspectAuth.merchant_country}
                </span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Created</span>
                <span className="font-mono text-wise-ink tabular-nums">
                  {formatTimeShort(inspectAuth.created_at)}
                </span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Expires</span>
                <span className="font-mono text-wise-ink tabular-nums">
                  {formatTimeShort(inspectAuth.expires_at)}
                </span>
              </div>
            </div>
          </div>
        )}
      </OverlayModal>

      {/* Double-Entry Journal Modal */}
      <OverlayModal
        open={Boolean(inspectTx)}
        onClose={() => setInspectTxId(null)}
        title={inspectTx ? inspectTx.transaction_type : "Journal"}
        subtitle={inspectTx ? `${inspectTx.reference_type}:${inspectTx.reference_id}` : undefined}
        badge={
          inspectTx?.sealed && (
            <span className="inline-flex items-center gap-1 rounded-full bg-wise-bright px-2.5 py-0.5 text-xs font-bold text-wise-forest">
              <Lock className="h-3 w-3" /> Immutable Seal
            </span>
          )
        }
        maxWidthClass="max-w-2xl"
      >
        {inspectTx && (
          <div className="space-y-5">
            <div className="space-y-2">
              {inspectTx.legs.map((leg, i) => (
                <div
                  key={`${inspectTx.id}-${leg.account_id}-${i}`}
                  className="flex items-center justify-between gap-3 rounded-2xl border border-wise-border bg-wise-canvas/50 px-4 py-3 text-sm"
                >
                  <div className="flex min-w-0 items-center gap-3">
                    <span
                      className={`shrink-0 rounded-full px-2.5 py-0.5 font-mono text-xs font-bold ${
                        leg.direction === "DEBIT"
                          ? "bg-wise-subtle text-wise-forest"
                          : "bg-wise-bright text-wise-forest"
                      }`}
                    >
                      {leg.direction === "DEBIT" ? "DR" : "CR"}
                    </span>
                    <span className="truncate font-mono text-xs text-wise-ink">{leg.account_code}</span>
                  </div>
                  <span className="shrink-0 whitespace-nowrap font-mono font-bold text-wise-forest tabular-nums">
                    {formatMinorUnits(leg.amount_minor, leg.currency)}
                  </span>
                </div>
              ))}
            </div>

            <div className="space-y-2 rounded-2xl border border-wise-border p-4 text-xs">
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Transaction ID</span>
                <span className="font-mono text-wise-ink">{inspectTx.id}</span>
              </div>
              {inspectTx.reverses_transaction_id && (
                <div className="flex justify-between gap-4">
                  <span className="text-wise-muted">Reverses Journal</span>
                  <span className="font-mono text-wise-amber">{inspectTx.reverses_transaction_id}</span>
                </div>
              )}
              <div className="flex justify-between gap-4">
                <span className="text-wise-muted">Posted At</span>
                <span className="font-mono text-wise-ink tabular-nums">
                  {formatTimeShort(inspectTx.posted_at)}
                </span>
              </div>
            </div>
          </div>
        )}
      </OverlayModal>
    </div>
  );
}
