"use client";

import React, { useEffect, useState } from "react";
import { CreditCard, ArrowRightLeft, Lock, Unlock, RotateCcw, ShieldAlert } from "lucide-react";
import { api, ApiError, type AccountDTO, type AuthResponseDTO, type CardDTO } from "@/lib/api";
import { formatMinorUnits, formatScaledRate, shortID } from "@/lib/format";

interface TreasuryPosViewProps {
  accounts: AccountDTO[];
  cards: CardDTO[];
  onRefresh: () => Promise<void>;
  onNotify: (msg: string, tone?: "ok" | "error") => void;
}

const ACME_ORG_ID = "0193a000-0000-7000-8000-000000000001";

export function TreasuryPosView({ accounts, cards, onRefresh, onNotify }: TreasuryPosViewProps) {
  const [selectedCardId, setSelectedCardId] = useState<string>("");
  const [merchantId, setMerchantId] = useState("mrc_sncf_paris");
  const [mcc, setMcc] = useState("4112");
  const [country, setCountry] = useState("FR");
  const [amountMinor, setAmountMinor] = useState("10000");
  const [currency, setCurrency] = useState("EUR");
  const [submitting, setSubmitting] = useState(false);
  const [togglingCard, setTogglingCard] = useState<string | null>(null);
  const [lastAuth, setLastAuth] = useState<AuthResponseDTO | null>(null);
  const [lastRequest, setLastRequest] = useState<{
    idemKey: string;
    payload: {
      network: string;
      network_auth_id: string;
      card_id: string;
      merchant_id: string;
      mcc: string;
      merchant_country: string;
      merchant_amount_minor: string;
      merchant_currency: string;
    };
  } | null>(null);

  const acmeCards = cards.filter((c) => c.organization_id === ACME_ORG_ID);
  const visibleCards = acmeCards.length > 0 ? acmeCards : cards;

  useEffect(() => {
    if (!selectedCardId && visibleCards.length > 0) {
      setSelectedCardId(visibleCards[0].id);
    }
  }, [visibleCards, selectedCardId]);

  const customerAccounts = accounts.filter(
    (a) => a.organization_id === ACME_ORG_ID && a.category === "LIABILITY",
  );
  const fboAccounts = accounts.filter((a) => a.code.startsWith("1010:FBO_CASH:"));
  const overdraftAccounts = accounts.filter(
    (a) => a.organization_id === ACME_ORG_ID && a.code.includes("OVERDRAFT_RECEIVABLE"),
  );

  const handleToggleCardStatus = async (card: CardDTO) => {
    const next = card.status === "ACTIVE" ? "FROZEN" : "ACTIVE";
    setTogglingCard(card.id);
    try {
      await api.setCardStatus(card.id, next);
      await onRefresh();
      onNotify(`Card •••• ${card.last4} transitioned to ${next}`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Status update failed", "error");
    } finally {
      setTogglingCard(null);
    }
  };

  const executeAuth = async (mode: "fresh" | "replay" | "tamper") => {
    const cardId = selectedCardId || visibleCards[0]?.id;
    if (!cardId) {
      onNotify("No cards loaded", "error");
      return;
    }

    const trimmedAmt = amountMinor.trim();
    if (mode === "fresh" && (!/^\d+$/.test(trimmedAmt) || BigInt(trimmedAmt) <= BigInt(0))) {
      onNotify("Enter a positive integer amount in minor units", "error");
      return;
    }

    setSubmitting(true);
    try {
      let idemKey: string;
      let payload: {
        network: string;
        network_auth_id: string;
        card_id: string;
        merchant_id: string;
        mcc: string;
        merchant_country: string;
        merchant_amount_minor: string;
        merchant_currency: string;
      };

      if (mode === "fresh" || !lastRequest) {
        const sfx = Math.random().toString(36).slice(2, 9);
        idemKey = `pos-${sfx}`;
        payload = {
          network: "VISA",
          network_auth_id: `vis-${sfx}`,
          card_id: cardId,
          merchant_id: merchantId.trim() || "mrc_pos",
          mcc: mcc.trim() || "5999",
          merchant_country: country.trim().toUpperCase() || "US",
          merchant_amount_minor: trimmedAmt,
          merchant_currency: currency,
        };
      } else if (mode === "replay") {
        idemKey = lastRequest.idemKey;
        payload = lastRequest.payload;
      } else {
        idemKey = lastRequest.idemKey;
        const tamperedAmt = (BigInt(lastRequest.payload.merchant_amount_minor) + BigInt(1)).toString();
        payload = { ...lastRequest.payload, merchant_amount_minor: tamperedAmt };
      }

      const res = await api.authorize(idemKey, payload);
      if (mode === "fresh") {
        setLastRequest({ idemKey, payload });
      }
      setLastAuth(res);
      await onRefresh();
      onNotify(
        res.idempotent_replayed
          ? `Idempotent-Replayed: true -> returned exact T0 ${res.decision} (${shortID(res.authorization_id)})`
          : `${res.decision} (${res.response_code}) • Hold ${formatMinorUnits(res.hold_amount_minor, res.funding_currency || "USD")} • ${res.duration_ms}ms`,
      );
    } catch (err) {
      if (err instanceof ApiError) {
        onNotify(`${err.status} ${err.code}: ${err.message}`, "error");
      } else {
        onNotify(err instanceof Error ? err.message : "Authorization failed", "error");
      }
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="space-y-6">
      <section>
        <div className="mb-3 flex flex-wrap items-end justify-between gap-2">
          <div>
            <h1 className="font-display text-2xl font-extrabold tracking-tight text-wise-forest">
              Acme Global Treasury Balances
            </h1>
            <p className="text-sm text-wise-muted">
              Multi-currency operating pockets backed 1:1 by safeguarded FBO reserve accounts.
            </p>
          </div>
          <div className="flex flex-wrap gap-2">
            {fboAccounts.map((f) => (
              <div
                key={f.id}
                className="rounded-full border border-wise-border bg-wise-surface px-3 py-1 text-xs"
              >
                <span className="font-semibold text-wise-muted">FBO {f.currency}: </span>
                <span className="font-mono font-bold text-wise-forest tabular-nums">
                  {formatMinorUnits(f.posted_minor, f.currency)}
                </span>
              </div>
            ))}
          </div>
        </div>

        <div className="grid gap-4 md:grid-cols-3">
          {customerAccounts.map((acc) => {
            const ovd = overdraftAccounts.find((o) => o.currency === acc.currency);
            return (
              <div
                key={acc.id}
                className="rounded-2xl border border-wise-border bg-wise-surface p-5 shadow-sm"
              >
                <div className="flex items-center justify-between">
                  <span className="inline-flex items-center gap-1.5 rounded-full bg-wise-subtle px-2.5 py-0.5 font-mono text-xs font-bold text-wise-forest">
                    {acc.currency} POCKET
                  </span>
                  <span className="font-mono text-[11px] text-wise-muted tabular-nums">
                    v{acc.version}
                  </span>
                </div>

                <div className="mt-4">
                  <div className="text-xs font-semibold uppercase tracking-wider text-wise-muted">
                    Available Balance
                  </div>
                  <div className="mt-1 font-mono text-3xl font-bold tracking-tight text-wise-forest tabular-nums">
                    {formatMinorUnits(acc.available_minor, acc.currency)}
                  </div>
                </div>

                <dl className="mt-4 grid grid-cols-3 gap-2 border-t border-wise-border pt-3 text-xs">
                  <div>
                    <dt className="text-wise-muted">Posted</dt>
                    <dd className="mt-0.5 font-mono font-semibold text-wise-ink tabular-nums">
                      {formatMinorUnits(acc.posted_minor, acc.currency)}
                    </dd>
                  </div>
                  <div>
                    <dt className="text-wise-muted">Pending Holds</dt>
                    <dd className="mt-0.5 font-mono font-semibold text-wise-amber tabular-nums">
                      {formatMinorUnits(acc.pending_debit_minor, acc.currency)}
                    </dd>
                  </div>
                  <div>
                    <dt className="text-wise-muted">Overdraft Rec.</dt>
                    <dd className="mt-0.5 font-mono font-semibold text-wise-danger tabular-nums">
                      {formatMinorUnits(ovd?.posted_minor || "0", acc.currency)}
                    </dd>
                  </div>
                </dl>
              </div>
            );
          })}
        </div>
      </section>

      <div className="grid gap-6 lg:grid-cols-12">
        <section className="space-y-3 lg:col-span-7">
          <div className="flex items-center justify-between">
            <h2 className="font-display text-lg font-bold text-wise-forest">Corporate Cards</h2>
            <span className="text-xs text-wise-muted">{visibleCards.length} Acme cards</span>
          </div>

          <div className="space-y-3">
            {visibleCards.map((c) => {
              const active = c.status === "ACTIVE";
              const canToggle = c.status === "ACTIVE" || c.status === "FROZEN";
              return (
                <div
                  key={c.id}
                  onClick={() => setSelectedCardId(c.id)}
                  className={`cursor-pointer rounded-2xl border bg-wise-surface p-4 transition-all ${
                    selectedCardId === c.id
                      ? "border-wise-forest ring-2 ring-wise-bright"
                      : "border-wise-border hover:border-wise-forest/50"
                  }`}
                >
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="flex items-center gap-3">
                      <div className="flex h-10 w-10 items-center justify-center rounded-xl bg-wise-forest text-wise-bright">
                        <CreditCard className="h-5 w-5" />
                      </div>
                      <div>
                        <div className="flex items-center gap-2">
                          <span className="font-bold text-wise-ink">{c.cardholder_name}</span>
                          <span className="font-mono text-xs text-wise-muted tabular-nums">
                            •••• {c.last4}
                          </span>
                        </div>
                        <div className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs text-wise-muted">
                          <span>Auto-FX:</span>
                          {c.fallback_currencies.map((ccy, i) => (
                            <span
                              key={ccy}
                              className="rounded bg-wise-subtle px-1.5 py-0.5 font-mono text-[11px] font-semibold text-wise-forest"
                            >
                              {i + 1}. {ccy}
                            </span>
                          ))}
                          {c.blocked_mccs?.length > 0 && (
                            <span className="ml-1 rounded bg-wise-danger-bg px-1.5 py-0.5 font-mono text-[11px] text-wise-danger">
                              Blocked MCC: {c.blocked_mccs.join(",")}
                            </span>
                          )}
                        </div>
                      </div>
                    </div>

                    <div className="flex items-center gap-2">
                      <span
                        className={`rounded-full px-2.5 py-0.5 font-mono text-[11px] font-bold ${
                          active
                            ? "bg-wise-bright text-wise-forest"
                            : "bg-wise-amber-bg text-wise-amber"
                        }`}
                      >
                        {c.status}
                      </span>
                      {canToggle && (
                        <button
                          type="button"
                          disabled={togglingCard === c.id}
                          onClick={(e) => {
                            e.stopPropagation();
                            void handleToggleCardStatus(c);
                          }}
                          className="inline-flex items-center gap-1 rounded-full border border-wise-border px-2.5 py-1 text-xs font-semibold text-wise-forest hover:bg-wise-subtle"
                        >
                          {active ? <Lock className="h-3 w-3" /> : <Unlock className="h-3 w-3" />}
                          <span>{active ? "Freeze" : "Activate"}</span>
                        </button>
                      )}
                    </div>
                  </div>

                  <div className="mt-3 grid grid-cols-3 gap-2 border-t border-wise-border pt-2.5 text-xs">
                    <div>
                      <span className="text-wise-muted">Per Tx Limit: </span>
                      <span className="font-mono font-semibold tabular-nums">
                        {formatMinorUnits(c.per_tx_limit_minor, c.limit_currency)}
                      </span>
                    </div>
                    <div>
                      <span className="text-wise-muted">Daily Limit: </span>
                      <span className="font-mono font-semibold tabular-nums">
                        {formatMinorUnits(c.daily_limit_minor, c.limit_currency)}
                      </span>
                    </div>
                    <div>
                      <span className="text-wise-muted">Monthly Limit: </span>
                      <span className="font-mono font-semibold tabular-nums">
                        {formatMinorUnits(c.monthly_limit_minor, c.limit_currency)}
                      </span>
                    </div>
                  </div>
                </div>
              );
            })}
          </div>
        </section>

        <section className="rounded-2xl border border-wise-border bg-wise-surface p-5 shadow-sm lg:col-span-5">
          <div className="flex items-center gap-2">
            <ArrowRightLeft className="h-5 w-5 text-wise-forest" />
            <h2 className="font-display text-lg font-bold text-wise-forest">
              Real-Time POS Simulator
            </h2>
          </div>
          <p className="mt-1 text-xs text-wise-muted">
            Executes real ISO-style authorization inside bounded PostgreSQL lock timeouts with 50bps FX + 2% volatility buffer.
          </p>

          <div className="mt-4 space-y-3 text-sm">
            <div>
              <label className="mb-1 block text-xs font-semibold text-wise-muted">Card</label>
              <select
                value={selectedCardId}
                onChange={(e) => setSelectedCardId(e.target.value)}
                className="w-full rounded-xl border border-wise-border bg-wise-surface px-3 py-2 text-sm font-medium text-wise-ink focus:border-wise-forest focus:outline-none"
              >
                {visibleCards.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.cardholder_name} (•••• {c.last4}) [{c.base_currency}] - {c.status}
                  </option>
                ))}
              </select>
            </div>

            <div className="grid grid-cols-2 gap-3">
              <div>
                <label className="mb-1 block text-xs font-semibold text-wise-muted">
                  Amount (minor units)
                </label>
                <input
                  value={amountMinor}
                  onChange={(e) => setAmountMinor(e.target.value)}
                  className="w-full rounded-xl border border-wise-border px-3 py-2 font-mono text-sm tabular-nums focus:border-wise-forest focus:outline-none"
                  placeholder="10000"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-semibold text-wise-muted">
                  Merchant Currency
                </label>
                <select
                  value={currency}
                  onChange={(e) => setCurrency(e.target.value)}
                  className="w-full rounded-xl border border-wise-border bg-wise-surface px-3 py-2 font-mono text-sm focus:border-wise-forest focus:outline-none"
                >
                  <option value="EUR">EUR</option>
                  <option value="USD">USD</option>
                  <option value="GBP">GBP</option>
                  <option value="JPY">JPY</option>
                </select>
              </div>
            </div>

            <div className="grid grid-cols-3 gap-2.5">
              <div>
                <label className="mb-1 block text-xs font-semibold text-wise-muted">Merchant</label>
                <input
                  value={merchantId}
                  onChange={(e) => setMerchantId(e.target.value)}
                  className="w-full rounded-xl border border-wise-border px-2.5 py-2 font-mono text-xs focus:border-wise-forest focus:outline-none"
                />
              </div>
              <div>
                <label className="mb-1 block text-xs font-semibold text-wise-muted">MCC</label>
                <select
                  value={mcc}
                  onChange={(e) => setMcc(e.target.value)}
                  className="w-full rounded-xl border border-wise-border bg-wise-surface px-2.5 py-2 font-mono text-xs focus:border-wise-forest focus:outline-none"
                >
                  <option value="4112">4112 (Transit)</option>
                  <option value="5812">5812 (Dining/Tip)</option>
                  <option value="7372">7372 (Cloud SaaS)</option>
                  <option value="7011">7011 (Hotel)</option>
                  <option value="7995">7995 (Blocked)</option>
                </select>
              </div>
              <div>
                <label className="mb-1 block text-xs font-semibold text-wise-muted">Country</label>
                <input
                  value={country}
                  maxLength={2}
                  onChange={(e) => setCountry(e.target.value.toUpperCase())}
                  className="w-full rounded-xl border border-wise-border px-2.5 py-2 font-mono text-xs uppercase focus:border-wise-forest focus:outline-none"
                />
              </div>
            </div>

            <button
              type="button"
              disabled={submitting}
              onClick={() => void executeAuth("fresh")}
              className="w-full rounded-full bg-wise-bright px-4 py-2.5 text-sm font-bold text-wise-forest transition-colors hover:bg-wise-bright-hover disabled:opacity-50"
            >
              {submitting ? "Authorizing..." : "Authorize Card Swipe"}
            </button>

            {lastRequest && (
              <div className="grid grid-cols-2 gap-2 pt-1">
                <button
                  type="button"
                  disabled={submitting}
                  onClick={() => void executeAuth("replay")}
                  className="inline-flex items-center justify-center gap-1.5 rounded-full border border-wise-border px-3 py-1.5 text-xs font-semibold text-wise-forest hover:bg-wise-subtle"
                >
                  <RotateCcw className="h-3.5 w-3.5" />
                  <span>Replay Key (200)</span>
                </button>
                <button
                  type="button"
                  disabled={submitting}
                  onClick={() => void executeAuth("tamper")}
                  className="inline-flex items-center justify-center gap-1.5 rounded-full border border-wise-danger/40 bg-wise-danger-bg px-3 py-1.5 text-xs font-semibold text-wise-danger hover:bg-wise-danger/10"
                >
                  <ShieldAlert className="h-3.5 w-3.5" />
                  <span>+1c Tamper (422)</span>
                </button>
              </div>
            )}
          </div>

          {lastAuth && (
            <div className="mt-4 rounded-xl border border-wise-border bg-wise-canvas p-3.5 text-xs">
              <div className="flex items-center justify-between">
                <span
                  className={`rounded-full px-2.5 py-0.5 font-mono font-bold ${
                    lastAuth.decision === "APPROVED"
                      ? "bg-wise-bright text-wise-forest"
                      : "bg-wise-danger-bg text-wise-danger"
                  }`}
                >
                  {lastAuth.decision} ({lastAuth.response_code})
                </span>
                <span className="font-mono text-wise-muted tabular-nums">
                  {lastAuth.duration_ms}ms {lastAuth.idempotent_replayed ? "• REPLAYED" : ""}
                </span>
              </div>
              <dl className="mt-2.5 grid grid-cols-2 gap-2 font-mono tabular-nums">
                <div>
                  <dt className="text-wise-muted">Hold Reserved</dt>
                  <dd className="font-bold text-wise-forest">
                    {formatMinorUnits(lastAuth.hold_amount_minor, lastAuth.funding_currency || "USD")}
                  </dd>
                </div>
                <div>
                  <dt className="text-wise-muted">2% Vol Buffer</dt>
                  <dd className="font-bold text-wise-amber">
                    {formatMinorUnits(lastAuth.volatility_buffer_minor, lastAuth.funding_currency || "USD")}
                  </dd>
                </div>
                <div>
                  <dt className="text-wise-muted">Customer FX Rate</dt>
                  <dd className="font-semibold">{formatScaledRate(lastAuth.customer_rate_scaled)}</dd>
                </div>
                <div>
                  <dt className="text-wise-muted">Auth ID</dt>
                  <dd>{shortID(lastAuth.authorization_id)}</dd>
                </div>
              </dl>
            </div>
          )}
        </section>
      </div>
    </div>
  );
}
