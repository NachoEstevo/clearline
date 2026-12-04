"use client";

import React, { useState } from "react";
import { RotateCcw, FastForward, Lock, Play } from "lucide-react";
import { api, type AuthorizationItem, type LedgerTransactionDTO } from "@/lib/api";
import { formatMinorUnits, formatTimeShort, shortID } from "@/lib/format";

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
  const [busyId, setBusyId] = useState<string | null>(null);
  const [sweeping, setSweeping] = useState(false);

  const handleReverse = async (authId: string) => {
    setBusyId(authId);
    try {
      const res = await api.reverseAuth(authId);
      await onRefresh();
      onNotify(`Authorization ${shortID(authId)} -> ${res.new_status} (released ${res.released_minor})`);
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
      onNotify(`Moved expires_at into the past for ${shortID(authId)}; run Expiry Sweeper next`);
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
      onNotify(`Expiry sweeper released ${res.expired_count} stale holds`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Expiry sweep failed", "error");
    } finally {
      setSweeping(false);
    }
  };

  return (
    <div className="space-y-6">
      <section className="rounded-2xl border border-wise-border bg-wise-surface p-5 shadow-sm">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="font-display text-lg font-bold text-wise-forest">
              Authorization Hold Lifecycle
            </h2>
            <p className="text-xs text-wise-muted">
              Track AUTHORIZED holds, trigger at-most-once reversals, or time-travel expiry + sweep.
            </p>
          </div>
          <button
            type="button"
            disabled={sweeping}
            onClick={() => void handleExpireSweep()}
            className="inline-flex items-center gap-1.5 rounded-full bg-wise-forest px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-wise-forest-soft disabled:opacity-50"
          >
            <Play className="h-3.5 w-3.5 text-wise-bright" />
            <span>{sweeping ? "Sweeping..." : "Run Hold Expiry Sweeper"}</span>
          </button>
        </div>

        <div className="overflow-x-auto">
          <table className="w-full border-collapse text-left text-xs">
            <thead>
              <tr className="border-b border-wise-border text-wise-muted">
                <th className="py-2 pr-3 font-semibold">Auth / Network ID</th>
                <th className="py-2 pr-3 font-semibold">Merchant / MCC</th>
                <th className="py-2 pr-3 font-semibold">Status</th>
                <th className="py-2 pr-3 text-right font-semibold">Merchant Amt</th>
                <th className="py-2 pr-3 text-right font-semibold">Remaining Hold</th>
                <th className="py-2 pr-3 font-semibold">Created</th>
                <th className="py-2 text-right font-semibold">Actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-wise-border/70">
              {authorizations.map((a) => {
                const canRelease = a.status === "AUTHORIZED" || a.status === "PARTIALLY_CAPTURED";
                return (
                  <tr key={a.id} className="hover:bg-wise-canvas/60">
                    <td className="py-2.5 pr-3 font-mono">
                      <div className="font-semibold text-wise-ink">{shortID(a.id)}</div>
                      <div className="text-[11px] text-wise-muted">{a.network_auth_id}</div>
                    </td>
                    <td className="py-2.5 pr-3">
                      <div className="font-medium">{a.merchant_id}</div>
                      <div className="font-mono text-[11px] text-wise-muted">
                        MCC {a.mcc} • {a.merchant_country}
                      </div>
                    </td>
                    <td className="py-2.5 pr-3">
                      <span
                        className={`rounded-full px-2 py-0.5 font-mono text-[11px] font-bold ${
                          a.status === "AUTHORIZED" || a.status === "PARTIALLY_CAPTURED"
                            ? "bg-wise-amber-bg text-wise-amber"
                            : a.status === "DECLINED"
                              ? "bg-wise-danger-bg text-wise-danger"
                              : "bg-wise-subtle text-wise-forest"
                        }`}
                      >
                        {a.status}
                      </span>
                    </td>
                    <td className="py-2.5 pr-3 text-right font-mono font-semibold tabular-nums">
                      {formatMinorUnits(a.merchant_amount_minor, a.merchant_currency)}
                    </td>
                    <td className="py-2.5 pr-3 text-right font-mono font-semibold text-wise-forest tabular-nums">
                      {formatMinorUnits(a.remaining_hold_amount_minor, a.funding_currency || a.merchant_currency)}
                    </td>
                    <td className="py-2.5 pr-3 font-mono text-[11px] text-wise-muted tabular-nums">
                      {formatTimeShort(a.created_at)}
                    </td>
                    <td className="py-2.5 text-right">
                      {canRelease ? (
                        <div className="inline-flex gap-1.5">
                          <button
                            type="button"
                            disabled={busyId === a.id}
                            onClick={() => void handleReverse(a.id)}
                            className="inline-flex items-center gap-1 rounded-full border border-wise-border px-2.5 py-1 text-[11px] font-semibold text-wise-forest hover:bg-wise-subtle"
                          >
                            <RotateCcw className="h-3 w-3" />
                            <span>Reverse</span>
                          </button>
                          <button
                            type="button"
                            disabled={busyId === a.id}
                            onClick={() => void handleFastForward(a.id)}
                            title="Move expires_at back 14 days for expiry sweep demo"
                            className="inline-flex items-center gap-1 rounded-full border border-wise-border px-2.5 py-1 text-[11px] font-semibold text-wise-muted hover:bg-wise-subtle"
                          >
                            <FastForward className="h-3 w-3" />
                            <span>Expire</span>
                          </button>
                        </div>
                      ) : (
                        <span className="font-mono text-[11px] text-wise-muted">—</span>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>

      <section className="rounded-2xl border border-wise-border bg-wise-surface p-5 shadow-sm">
        <div className="mb-4">
          <h2 className="font-display text-lg font-bold text-wise-forest">
            Sealed Double-Entry Journals (Append-Only GL)
          </h2>
          <p className="text-xs text-wise-muted">
            Every journal balances strictly per currency (`SUM(DR) = SUM(CR)`) and becomes immutable once sealed via PostgreSQL transaction XID trigger.
          </p>
        </div>

        <div className="space-y-3">
          {transactions.map((tx) => (
            <div key={tx.id} className="rounded-xl border border-wise-border bg-wise-canvas/50 p-3.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <span className="rounded-full bg-wise-forest px-2.5 py-0.5 font-mono text-[11px] font-bold text-wise-bright">
                    {tx.transaction_type}
                  </span>
                  <span className="font-mono text-xs font-semibold text-wise-ink">{shortID(tx.id)}</span>
                  <span className="font-mono text-xs text-wise-muted">
                    {tx.reference_type}:{tx.reference_id}
                  </span>
                  {tx.reverses_transaction_id && (
                    <span className="rounded bg-wise-amber-bg px-2 py-0.5 font-mono text-[11px] text-wise-amber">
                      REVERSES {shortID(tx.reverses_transaction_id)}
                    </span>
                  )}
                </div>
                <div className="flex items-center gap-2 font-mono text-[11px] text-wise-muted tabular-nums">
                  {tx.sealed && (
                    <span className="inline-flex items-center gap-1 rounded-full bg-wise-bright/60 px-2 py-0.5 font-semibold text-wise-forest">
                      <Lock className="h-3 w-3" /> SEALED
                    </span>
                  )}
                  <span>{formatTimeShort(tx.posted_at)}</span>
                </div>
              </div>

              <div className="mt-2.5 grid gap-1.5 sm:grid-cols-2">
                {tx.legs.map((leg, i) => (
                  <div
                    key={`${tx.id}-${leg.account_id}-${i}`}
                    className="flex items-center justify-between rounded-lg border border-wise-border/70 bg-wise-surface px-3 py-1.5 text-xs"
                  >
                    <div className="flex items-center gap-2">
                      <span
                        className={`rounded px-1.5 py-0.5 font-mono text-[10px] font-bold ${
                          leg.direction === "DEBIT"
                            ? "bg-wise-subtle text-wise-forest"
                            : "bg-wise-bright/60 text-wise-forest"
                        }`}
                      >
                        {leg.direction === "DEBIT" ? "DR" : "CR"}
                      </span>
                      <span className="font-mono text-[11px] text-wise-ink">{leg.account_code}</span>
                    </div>
                    <span className="font-mono font-bold text-wise-ink tabular-nums">
                      {formatMinorUnits(leg.amount_minor, leg.currency)}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          ))}
        </div>
      </section>
    </div>
  );
}
