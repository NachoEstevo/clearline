"use client";

import React, { useEffect, useRef, useState } from "react";
import {
  CreditCard,
  Lock,
  Unlock,
  RotateCcw,
  ShieldAlert,
  ChevronRight,
  ChevronDown,
  ShieldCheck,
  Info,
} from "lucide-react";
import { api, ApiError, type AccountDTO, type AuthResponseDTO, type CardDTO } from "@/lib/api";
import {
  currencySymbol,
  formatMinorUnits,
  formatScaledRate,
  parseDecimalToMinorUnits,
  shortID,
} from "@/lib/format";
import { CurrencyBadge, getCurrencyName } from "@/components/ui/CurrencyBadge";
import { CustomSelect, type CustomSelectOption } from "@/components/ui/CustomSelect";
import { OverlayModal } from "@/components/ui/OverlayModal";
import { Tooltip } from "@/components/ui/Tooltip";
import { SuccessCheck } from "@/components/ui/SuccessCheck";
import { TextSwap } from "@/components/ui/TextSwap";

interface TreasuryPosViewProps {
  accounts: AccountDTO[];
  cards: CardDTO[];
  onRefresh: () => Promise<void>;
  onNotify: (msg: string, tone?: "ok" | "error") => void;
}

const DEFAULT_ORG_ID = "0193a000-0000-7000-8000-000000000001";

const CURRENCY_OPTIONS: CustomSelectOption[] = [
  { value: "EUR", label: "EUR", sublabel: "Euro", badge: "€" },
  { value: "USD", label: "USD", sublabel: "US Dollar", badge: "$" },
  { value: "GBP", label: "GBP", sublabel: "British Pound", badge: "£" },
  { value: "JPY", label: "JPY", sublabel: "Japanese Yen", badge: "¥" },
];

const MCC_OPTIONS: CustomSelectOption[] = [
  { value: "4112", label: "4112 Transit", sublabel: "Rail, metro & commuter lines" },
  { value: "5812", label: "5812 Dining", sublabel: "Restaurants & cafes" },
  { value: "7372", label: "7372 SaaS", sublabel: "Cloud & software subscriptions" },
  { value: "7011", label: "7011 Hotel", sublabel: "Lodging & travel stays" },
  { value: "7995", label: "7995 Blocked", sublabel: "Restricted gambling MCC", badge: "Blocked" },
];

export function TreasuryPosView({ accounts, cards, onRefresh, onNotify }: TreasuryPosViewProps) {
  const [selectedCardId, setSelectedCardId] = useState<string>("");
  const [merchantId, setMerchantId] = useState("mrc_sncf_paris");
  const [mcc, setMcc] = useState("4112");
  const [country, setCountry] = useState("FR");
  const [amountInput, setAmountInput] = useState("100.00");
  const [currency, setCurrency] = useState("EUR");
  const [detailsOpen, setDetailsOpen] = useState(false);

  const [submitting, setSubmitting] = useState(false);
  const [togglingCard, setTogglingCard] = useState<string | null>(null);
  const [lastAuth, setLastAuth] = useState<AuthResponseDTO | null>(null);
  const [authCounter, setAuthCounter] = useState(0);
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

  const [inspectAccountId, setInspectAccountId] = useState<string | null>(null);
  const [inspectCardId, setInspectCardId] = useState<string | null>(null);
  const [receiptOpen, setReceiptOpen] = useState(false);

  const [amountErrorMsg, setAmountErrorMsg] = useState("Enter a valid positive amount");
  const amountWrapRef = useRef<HTMLDivElement | null>(null);
  const amountInputWrapRef = useRef<HTMLDivElement | null>(null);
  const shakeTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const revertTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const inspectAccount = accounts.find((a) => a.id === inspectAccountId) ?? null;
  const inspectCard = cards.find((c) => c.id === inspectCardId) ?? null;

  const orgCards = cards.filter((c) => c.organization_id === DEFAULT_ORG_ID);
  const visibleCards = orgCards.length > 0 ? orgCards : cards;

  useEffect(() => {
    if (!selectedCardId && visibleCards.length > 0) {
      setSelectedCardId(visibleCards[0].id);
    }
  }, [visibleCards, selectedCardId]);

  useEffect(() => {
    return () => {
      if (shakeTimerRef.current) clearTimeout(shakeTimerRef.current);
      if (revertTimerRef.current) clearTimeout(revertTimerRef.current);
    };
  }, []);

  const customerAccounts = accounts.filter(
    (a) => a.organization_id === DEFAULT_ORG_ID && a.category === "LIABILITY",
  );
  const fboAccounts = accounts.filter((a) => a.code.startsWith("1010:FBO_CASH:"));
  const overdraftAccounts = accounts.filter(
    (a) => a.organization_id === DEFAULT_ORG_ID && a.code.includes("OVERDRAFT_RECEIVABLE"),
  );

  const cardOptions: CustomSelectOption[] = visibleCards.map((c) => ({
    value: c.id,
    label: `${c.cardholder_name} · •••• ${c.last4}`,
    sublabel: `Primary ${c.base_currency}`,
    badge: c.status,
  }));

  const clearAmountError = () => {
    if (shakeTimerRef.current) {
      clearTimeout(shakeTimerRef.current);
      shakeTimerRef.current = null;
    }
    if (revertTimerRef.current) {
      clearTimeout(revertTimerRef.current);
      revertTimerRef.current = null;
    }
    amountWrapRef.current?.classList.remove("is-error");
    amountInputWrapRef.current?.classList.remove("is-error", "is-shaking");
  };

  const triggerAmountShake = (message: string) => {
    setAmountErrorMsg(message);
    const wrap = amountWrapRef.current;
    const input = amountInputWrapRef.current;
    if (!wrap || !input) return;

    const cs = getComputedStyle(document.documentElement);
    const ms = (name: string, fb: number) => {
      const v = parseFloat(cs.getPropertyValue(name));
      return Number.isFinite(v) ? v : fb;
    };

    wrap.classList.add("is-error");
    input.classList.add("is-error");

    if (shakeTimerRef.current) clearTimeout(shakeTimerRef.current);
    input.classList.remove("is-shaking");
    void input.offsetWidth;
    input.classList.add("is-shaking");

    const shakeMs = ms("--shake-dur-a", 80) * 2 + ms("--shake-dur-b", 60) * 2;
    shakeTimerRef.current = setTimeout(() => {
      shakeTimerRef.current = null;
      input.classList.remove("is-shaking");
    }, shakeMs + 20);

    if (revertTimerRef.current) clearTimeout(revertTimerRef.current);
    const hold = ms("--revert-hold", 3000);
    revertTimerRef.current = setTimeout(() => {
      revertTimerRef.current = null;
      wrap.classList.remove("is-error");
      input.classList.remove("is-error");
    }, shakeMs + hold);
  };

  const handleCurrencyChange = (nextCurrency: string) => {
    setCurrency(nextCurrency);
    clearAmountError();
  };

  const handleToggleCardStatus = async (card: CardDTO) => {
    const next = card.status === "ACTIVE" ? "FROZEN" : "ACTIVE";
    setTogglingCard(card.id);
    try {
      await api.setCardStatus(card.id, next);
      await onRefresh();
      onNotify(`Card •••• ${card.last4} is now ${next.toLowerCase()}`);
    } catch (err) {
      onNotify(err instanceof Error ? err.message : "Status update failed", "error");
    } finally {
      setTogglingCard(null);
    }
  };

  const executeAuth = async (mode: "fresh" | "replay" | "tamper") => {
    const cardId = selectedCardId || visibleCards[0]?.id;
    if (!cardId) {
      onNotify("No cards loaded yet", "error");
      return;
    }

    let minorUnits: string | null = null;
    if (mode === "fresh" || !lastRequest) {
      minorUnits = parseDecimalToMinorUnits(amountInput, currency);
      if (!minorUnits) {
        triggerAmountShake(
          currency === "JPY"
            ? "Enter a positive whole amount for JPY"
            : `Enter a positive ${currency} amount (up to 2 decimals)`,
        );
        return;
      }
      clearAmountError();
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
          merchant_amount_minor: minorUnits!,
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
      setAuthCounter((c) => c + 1);
      await onRefresh();
      onNotify(
        res.idempotent_replayed
          ? `Idempotent replay matched · ${res.decision} (${shortID(res.authorization_id)})`
          : `${res.decision} · Hold ${formatMinorUnits(res.hold_amount_minor, res.funding_currency || "USD")} (${res.duration_ms}ms)`,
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

  const inspectedFbo = inspectAccount
    ? fboAccounts.find((f) => f.currency === inspectAccount.currency)
    : undefined;
  const inspectedOverdraft = inspectAccount
    ? overdraftAccounts.find((o) => o.currency === inspectAccount.currency)
    : undefined;

  return (
    <div className="space-y-10">
      {/* Tier 1: Hero Multi-Currency Accounts */}
      <section>
        <div className="mb-5 flex flex-wrap items-center justify-between gap-3">
          <div>
            <h1 className="font-display text-3xl font-extrabold tracking-tight text-wise-forest">
              Accounts
            </h1>
            <p className="mt-1 text-sm text-wise-muted">
              Multi-currency corporate pockets with instant Auto-FX fallback.
            </p>
          </div>

          <Tooltip
            content="Every customer pocket is backed 1:1 by safeguarded FBO reserve accounts in PostgreSQL."
            align="right"
          >
            <span className="inline-flex cursor-help items-center gap-2 rounded-full border border-wise-border bg-wise-surface px-3.5 py-1.5 text-xs font-semibold text-wise-forest">
              <ShieldCheck className="h-4 w-4 text-wise-forest" />
              <span>FBO 1:1 Safeguarded</span>
            </span>
          </Tooltip>
        </div>

        <div className="grid grid-cols-1 gap-5 md:grid-cols-3">
          {customerAccounts.map((acc) => {
            const hasPending = BigInt(acc.pending_debit_minor || "0") > BigInt(0);
            return (
              <button
                key={acc.id}
                type="button"
                onClick={() => setInspectAccountId(acc.id)}
                className="group flex flex-col justify-between rounded-3xl border border-wise-border bg-wise-surface p-6 text-left shadow-xs transition-all duration-200 hover:-translate-y-0.5 hover:border-wise-forest/40 hover:shadow-md focus:outline-none focus:ring-2 focus:ring-wise-forest/30"
              >
                <div className="flex w-full items-center justify-between">
                  <div className="flex items-center gap-3">
                    <CurrencyBadge currency={acc.currency} size="md" />
                    <div>
                      <div className="font-display text-base font-bold text-wise-ink">
                        {acc.currency}
                      </div>
                      <div className="text-xs text-wise-muted">{getCurrencyName(acc.currency)}</div>
                    </div>
                  </div>
                  <ChevronRight className="h-4 w-4 text-wise-muted transition-transform duration-150 group-hover:translate-x-0.5 group-hover:text-wise-forest" />
                </div>

                <div className="mt-7">
                  <div className="font-display text-3xl font-extrabold tracking-tight text-wise-forest tabular-nums xl:text-4xl">
                    {formatMinorUnits(acc.available_minor, acc.currency)}
                  </div>
                  <div className="mt-2 flex items-center gap-2">
                    {hasPending ? (
                      <span className="rounded-full bg-wise-amber-bg px-2.5 py-0.5 text-xs font-semibold text-wise-amber tabular-nums">
                        {formatMinorUnits(acc.pending_debit_minor, acc.currency)} held
                      </span>
                    ) : (
                      <span className="text-xs font-medium text-wise-muted">Available balance</span>
                    )}
                  </div>
                </div>
              </button>
            );
          })}
        </div>
      </section>

      {/* Tier 2: Cards + Payment Simulator */}
      <div className="grid grid-cols-1 items-start gap-8 lg:grid-cols-12">
        {/* Left: Corporate Cards */}
        <section className="space-y-4 lg:col-span-7">
          <div className="flex items-center justify-between">
            <h2 className="font-display text-xl font-bold text-wise-forest">Cards</h2>
            <span className="text-sm font-medium text-wise-muted">{visibleCards.length} issued</span>
          </div>

          <div className="space-y-3.5">
            {visibleCards.map((c) => {
              const active = c.status === "ACTIVE";
              const canToggle = c.status === "ACTIVE" || c.status === "FROZEN";
              const selected = selectedCardId === c.id;
              return (
                <div
                  key={c.id}
                  className={`flex items-center justify-between gap-4 rounded-2xl border bg-wise-surface p-5 transition-all duration-150 hover:border-wise-forest/45 hover:shadow-sm ${
                    selected ? "border-wise-forest/60 ring-2 ring-wise-bright/70" : "border-wise-border"
                  }`}
                >
                  <button
                    type="button"
                    onClick={() => setInspectCardId(c.id)}
                    className="group flex min-w-0 flex-1 items-center gap-4 text-left focus:outline-none"
                  >
                    <div className="flex h-11 w-14 shrink-0 items-center justify-center rounded-xl bg-wise-forest text-wise-bright shadow-xs">
                      <CreditCard className="h-5 w-5" />
                    </div>
                    <div className="min-w-0">
                      <div className="flex items-center gap-2.5">
                        <span className="truncate font-display text-base font-bold text-wise-ink group-hover:text-wise-forest">
                          {c.cardholder_name}
                        </span>
                        <span
                          className={`shrink-0 rounded-full px-2.5 py-0.5 text-[11px] font-bold ${
                            active
                              ? "bg-wise-bright/65 text-wise-forest"
                              : c.status === "FROZEN"
                                ? "bg-wise-amber-bg text-wise-amber"
                                : "bg-wise-subtle text-wise-muted"
                          }`}
                        >
                          {c.status === "ACTIVE" ? "Active" : c.status === "FROZEN" ? "Frozen" : c.status}
                        </span>
                      </div>
                      <div className="mt-1 flex items-center gap-2 text-xs text-wise-muted tabular-nums">
                        <span className="font-mono">•••• {c.last4}</span>
                        <span>·</span>
                        <span>{c.base_currency} primary</span>
                      </div>
                    </div>
                  </button>

                  <div className="flex shrink-0 items-center gap-2">
                    {canToggle && (
                      <button
                        type="button"
                        disabled={togglingCard === c.id}
                        onClick={() => void handleToggleCardStatus(c)}
                        className="inline-flex h-9 items-center gap-1.5 rounded-full border border-wise-border bg-wise-surface px-3.5 text-xs font-semibold text-wise-forest transition-colors hover:bg-wise-canvas disabled:opacity-50"
                      >
                        {active ? <Lock className="h-3.5 w-3.5" /> : <Unlock className="h-3.5 w-3.5" />}
                        <span>{active ? "Freeze" : "Activate"}</span>
                      </button>
                    )}
                    <button
                      type="button"
                      aria-label={`Inspect card ${c.cardholder_name}`}
                      onClick={() => setInspectCardId(c.id)}
                      className="flex h-8 w-8 items-center justify-center rounded-full text-wise-muted transition-colors hover:bg-wise-canvas hover:text-wise-forest"
                    >
                      <ChevronRight className="h-4 w-4" />
                    </button>
                  </div>
                </div>
              );
            })}
          </div>
        </section>

        {/* Right: Wise-inspired Payment Simulator */}
        <section className="rounded-3xl border border-wise-border bg-wise-surface p-6 shadow-sm sm:p-7 lg:col-span-5">
          <div className="flex items-start justify-between gap-3">
            <div>
              <h2 className="font-display text-xl font-bold text-wise-forest">Simulate payment</h2>
              <p className="mt-1 text-xs text-wise-muted">
                Instant ISO-style card swipe with live ledger locking.
              </p>
            </div>
            <Tooltip
              content="Executes bounded PostgreSQL row locks, 50 bps FX conversion, and a 2% volatility buffer."
              align="right"
            >
              <button
                type="button"
                aria-label="Simulation info"
                className="flex h-8 w-8 items-center justify-center rounded-full text-wise-muted transition-colors hover:bg-wise-canvas hover:text-wise-forest"
              >
                <Info className="h-4 w-4" />
              </button>
            </Tooltip>
          </div>

          <div className="mt-6 space-y-4">
            <div>
              <label className="mb-1.5 block text-xs font-semibold text-wise-muted">Card</label>
              <CustomSelect
                value={selectedCardId}
                onChange={setSelectedCardId}
                options={cardOptions}
                placeholder="Select corporate card"
                ariaLabel="Select corporate card"
                origin="top-center"
              />
            </div>

            <div className="grid grid-cols-12 gap-3">
              <div ref={amountWrapRef} className="t-input-wrap col-span-7">
                <label className="mb-1.5 block text-xs font-semibold text-wise-muted">Amount</label>
                <div
                  ref={amountInputWrapRef}
                  className="t-input flex h-11 items-center rounded-xl border border-wise-border bg-wise-surface px-3.5 focus-within:border-wise-forest focus-within:ring-2 focus-within:ring-wise-bright/60 [&.is-error]:border-wise-danger [&.is-error]:ring-2 [&.is-error]:ring-wise-danger/20"
                >
                  <span className="mr-1.5 font-display text-base font-bold text-wise-muted">
                    {currencySymbol(currency).trim()}
                  </span>
                  <input
                    value={amountInput}
                    onChange={(e) => {
                      setAmountInput(e.target.value);
                      clearAmountError();
                    }}
                    inputMode="decimal"
                    className="w-full bg-transparent font-display text-base font-bold text-wise-ink tabular-nums focus:outline-none"
                    placeholder={currency === "JPY" ? "5000" : "100.00"}
                  />
                </div>
                <p className="t-error-msg mt-1 text-xs font-medium text-wise-danger">
                  {amountErrorMsg}
                </p>
              </div>

              <div className="col-span-5">
                <label className="mb-1.5 block text-xs font-semibold text-wise-muted">Currency</label>
                <CustomSelect
                  value={currency}
                  onChange={handleCurrencyChange}
                  options={CURRENCY_OPTIONS}
                  ariaLabel="Merchant currency"
                  origin="top-right"
                />
              </div>
            </div>

            <div>
              <label className="mb-1.5 block text-xs font-semibold text-wise-muted">
                Merchant category
              </label>
              <CustomSelect
                value={mcc}
                onChange={setMcc}
                options={MCC_OPTIONS}
                ariaLabel="Merchant category code"
                origin="top-center"
              />
            </div>

            <div>
              <button
                type="button"
                onClick={() => setDetailsOpen((v) => !v)}
                className="inline-flex items-center gap-1.5 text-xs font-semibold text-wise-forest hover:underline"
              >
                <span>Merchant details</span>
                <ChevronDown
                  className={`h-3.5 w-3.5 transition-transform duration-200 ${
                    detailsOpen ? "rotate-180" : ""
                  }`}
                />
              </button>

              <div
                className={`grid transition-[grid-template-rows] duration-300 ease-out ${
                  detailsOpen ? "mt-3 grid-rows-[1fr]" : "grid-rows-[0fr]"
                }`}
              >
                <div className="overflow-hidden">
                  <div
                    className="t-panel-slide grid grid-cols-3 gap-3 pb-1"
                    data-open={detailsOpen ? "true" : "false"}
                  >
                    <div className="col-span-2">
                      <label className="mb-1 block text-xs font-medium text-wise-muted">
                        Merchant ID
                      </label>
                      <input
                        value={merchantId}
                        onChange={(e) => setMerchantId(e.target.value)}
                        className="h-10 w-full rounded-xl border border-wise-border px-3 font-mono text-xs text-wise-ink focus:border-wise-forest focus:outline-none"
                      />
                    </div>
                    <div>
                      <label className="mb-1 block text-xs font-medium text-wise-muted">
                        Country
                      </label>
                      <input
                        value={country}
                        maxLength={2}
                        onChange={(e) => setCountry(e.target.value.toUpperCase())}
                        className="h-10 w-full rounded-xl border border-wise-border px-3 font-mono text-xs uppercase text-wise-ink focus:border-wise-forest focus:outline-none"
                      />
                    </div>
                  </div>
                </div>
              </div>
            </div>

            <button
              type="button"
              disabled={submitting}
              onClick={() => void executeAuth("fresh")}
              className="mt-1 flex h-12 w-full items-center justify-center rounded-full bg-wise-bright px-6 text-base font-bold text-wise-forest transition-all duration-150 hover:bg-wise-bright-hover active:scale-[0.98] disabled:opacity-60"
            >
              <TextSwap text={submitting ? "Authorizing..." : "Authorize payment"} />
            </button>

            {lastRequest && (
              <div className="grid grid-cols-2 gap-2.5 pt-1">
                <button
                  type="button"
                  disabled={submitting}
                  onClick={() => void executeAuth("replay")}
                  className="inline-flex h-9 items-center justify-center gap-1.5 rounded-full border border-wise-border text-xs font-semibold text-wise-forest transition-colors hover:bg-wise-canvas"
                >
                  <RotateCcw className="h-3.5 w-3.5" />
                  <span>Replay Key (200)</span>
                </button>
                <button
                  type="button"
                  disabled={submitting}
                  onClick={() => void executeAuth("tamper")}
                  className="inline-flex h-9 items-center justify-center gap-1.5 rounded-full border border-wise-danger/30 bg-wise-danger-bg text-xs font-semibold text-wise-danger transition-colors hover:bg-wise-danger/10"
                >
                  <ShieldAlert className="h-3.5 w-3.5" />
                  <span>+1c Tamper (422)</span>
                </button>
              </div>
            )}
          </div>

          {lastAuth && (
            <div className="mt-6 rounded-2xl border border-wise-border bg-wise-canvas/70 p-4">
              <div className="flex items-center justify-between gap-3">
                <div className="flex items-center gap-2.5">
                  {lastAuth.decision === "APPROVED" ? (
                    <span className="flex h-8 w-8 items-center justify-center rounded-full bg-wise-bright text-wise-forest">
                      <SuccessCheck
                        active={true}
                        triggerKey={`${lastAuth.authorization_id}-${authCounter}`}
                        size={18}
                      />
                    </span>
                  ) : (
                    <span className="flex h-8 w-8 items-center justify-center rounded-full bg-wise-danger-bg text-wise-danger">
                      <ShieldAlert className="h-4 w-4" />
                    </span>
                  )}
                  <div>
                    <div className="text-sm font-bold text-wise-ink">
                      {lastAuth.decision === "APPROVED" ? "Approved" : `Declined (${lastAuth.response_code})`}
                    </div>
                    <div className="text-xs text-wise-muted tabular-nums">
                      Hold{" "}
                      <strong className="text-wise-forest">
                        {formatMinorUnits(lastAuth.hold_amount_minor, lastAuth.funding_currency || "USD")}
                      </strong>{" "}
                      · {lastAuth.duration_ms}ms
                      {lastAuth.idempotent_replayed ? " · Replayed" : ""}
                    </div>
                  </div>
                </div>

                <button
                  type="button"
                  onClick={() => setReceiptOpen(true)}
                  className="shrink-0 rounded-full border border-wise-border bg-wise-surface px-3 py-1.5 text-xs font-semibold text-wise-forest transition-colors hover:bg-wise-subtle"
                >
                  View details
                </button>
              </div>
            </div>
          )}
        </section>
      </div>

      {/* Overlay 1: Account Pocket Details */}
      <OverlayModal
        open={Boolean(inspectAccount)}
        onClose={() => setInspectAccountId(null)}
        title={inspectAccount ? `${inspectAccount.currency} Account` : "Account"}
        subtitle={inspectAccount ? `${getCurrencyName(inspectAccount.currency)} operating pocket` : undefined}
        badge={
          inspectAccount && (
            <span className="rounded-full bg-wise-subtle px-2.5 py-0.5 font-mono text-xs font-semibold text-wise-forest tabular-nums">
              v{inspectAccount.version}
            </span>
          )
        }
      >
        {inspectAccount && (
          <div className="space-y-6">
            <div className="rounded-2xl bg-wise-canvas p-5">
              <div className="text-xs font-semibold uppercase tracking-wider text-wise-muted">
                Available Balance
              </div>
              <div className="mt-1 font-display text-4xl font-extrabold tracking-tight text-wise-forest tabular-nums">
                {formatMinorUnits(inspectAccount.available_minor, inspectAccount.currency)}
              </div>
            </div>

            <dl className="grid grid-cols-2 gap-4 text-sm">
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs font-medium text-wise-muted">Posted GL Balance</dt>
                <dd className="mt-1 font-mono text-base font-bold text-wise-ink tabular-nums">
                  {formatMinorUnits(inspectAccount.posted_minor, inspectAccount.currency)}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="flex items-center gap-1 text-xs font-medium text-wise-muted">
                  <span>Pending Holds</span>
                  <Tooltip content="Operational card holds reserving available liquidity before T+1 clearing posts.">
                    <Info className="h-3.5 w-3.5 cursor-help" />
                  </Tooltip>
                </dt>
                <dd className="mt-1 font-mono text-base font-bold text-wise-amber tabular-nums">
                  {formatMinorUnits(inspectAccount.pending_debit_minor, inspectAccount.currency)}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs font-medium text-wise-muted">FBO 1:1 Reserve</dt>
                <dd className="mt-1 font-mono text-base font-bold text-wise-forest tabular-nums">
                  {formatMinorUnits(inspectedFbo?.posted_minor || "0", inspectAccount.currency)}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs font-medium text-wise-muted">Overdraft Receivable</dt>
                <dd className="mt-1 font-mono text-base font-bold text-wise-danger tabular-nums">
                  {formatMinorUnits(inspectedOverdraft?.posted_minor || "0", inspectAccount.currency)}
                </dd>
              </div>
            </dl>

            <div className="space-y-2 rounded-2xl border border-wise-border p-4 text-xs">
              <div className="flex items-center justify-between gap-4">
                <span className="text-wise-muted">Account Code</span>
                <span className="font-mono font-semibold text-wise-ink">{inspectAccount.code}</span>
              </div>
              <div className="flex items-center justify-between gap-4">
                <span className="text-wise-muted">Account ID</span>
                <span className="font-mono text-wise-ink">{inspectAccount.id}</span>
              </div>
            </div>
          </div>
        )}
      </OverlayModal>

      {/* Overlay 2: Card Details & Controls */}
      <OverlayModal
        open={Boolean(inspectCard)}
        onClose={() => setInspectCardId(null)}
        title={inspectCard ? inspectCard.cardholder_name : "Card"}
        subtitle={inspectCard ? `Corporate card •••• ${inspectCard.last4}` : undefined}
        badge={
          inspectCard && (
            <span
              className={`rounded-full px-2.5 py-0.5 text-xs font-bold ${
                inspectCard.status === "ACTIVE"
                  ? "bg-wise-bright text-wise-forest"
                  : "bg-wise-amber-bg text-wise-amber"
              }`}
            >
              {inspectCard.status}
            </span>
          )
        }
        footer={
          inspectCard && (
            <div className="flex w-full flex-wrap items-center justify-between gap-3">
              <button
                type="button"
                onClick={() => {
                  setSelectedCardId(inspectCard.id);
                  setInspectCardId(null);
                  onNotify(`Selected card •••• ${inspectCard.last4} for payment simulation`);
                }}
                className="rounded-full border border-wise-border bg-wise-surface px-4 py-2 text-sm font-semibold text-wise-forest hover:bg-wise-subtle"
              >
                Use in simulator
              </button>
              {(inspectCard.status === "ACTIVE" || inspectCard.status === "FROZEN") && (
                <button
                  type="button"
                  disabled={togglingCard === inspectCard.id}
                  onClick={() => void handleToggleCardStatus(inspectCard)}
                  className="inline-flex items-center gap-2 rounded-full bg-wise-bright px-5 py-2 text-sm font-bold text-wise-forest hover:bg-wise-bright-hover disabled:opacity-50"
                >
                  {inspectCard.status === "ACTIVE" ? (
                    <>
                      <Lock className="h-4 w-4" />
                      <span>Freeze Card</span>
                    </>
                  ) : (
                    <>
                      <Unlock className="h-4 w-4" />
                      <span>Activate Card</span>
                    </>
                  )}
                </button>
              )}
            </div>
          )
        }
      >
        {inspectCard && (
          <div className="space-y-6">
            <div>
              <div className="mb-2 text-xs font-semibold uppercase tracking-wider text-wise-muted">
                Auto-FX Funding Waterfall
              </div>
              <div className="flex flex-wrap items-center gap-2">
                {inspectCard.fallback_currencies.map((ccy, i) => (
                  <div
                    key={ccy}
                    className="inline-flex items-center gap-2 rounded-full border border-wise-border bg-wise-canvas px-3.5 py-1.5 text-xs font-bold text-wise-forest"
                  >
                    <span>{i + 1}.</span>
                    <CurrencyBadge currency={ccy} size="sm" />
                    <span>{ccy}</span>
                  </div>
                ))}
              </div>
            </div>

            <div>
              <div className="mb-2 text-xs font-semibold uppercase tracking-wider text-wise-muted">
                Spend Controls ({inspectCard.limit_currency})
              </div>
              <dl className="grid grid-cols-3 gap-3 text-sm">
                <div className="rounded-2xl border border-wise-border p-3.5">
                  <dt className="text-xs text-wise-muted">Per Transaction</dt>
                  <dd className="mt-1 font-mono font-bold text-wise-ink tabular-nums">
                    {formatMinorUnits(inspectCard.per_tx_limit_minor, inspectCard.limit_currency)}
                  </dd>
                </div>
                <div className="rounded-2xl border border-wise-border p-3.5">
                  <dt className="text-xs text-wise-muted">Daily Limit</dt>
                  <dd className="mt-1 font-mono font-bold text-wise-ink tabular-nums">
                    {formatMinorUnits(inspectCard.daily_limit_minor, inspectCard.limit_currency)}
                  </dd>
                </div>
                <div className="rounded-2xl border border-wise-border p-3.5">
                  <dt className="text-xs text-wise-muted">Monthly Limit</dt>
                  <dd className="mt-1 font-mono font-bold text-wise-ink tabular-nums">
                    {formatMinorUnits(inspectCard.monthly_limit_minor, inspectCard.limit_currency)}
                  </dd>
                </div>
              </dl>
            </div>

            {inspectCard.blocked_mccs?.length > 0 && (
              <div className="rounded-2xl border border-wise-danger/25 bg-wise-danger-bg p-4 text-xs text-wise-danger">
                <strong className="font-semibold">Blocked Merchant Categories:</strong>{" "}
                <span className="font-mono">{inspectCard.blocked_mccs.join(", ")}</span>
              </div>
            )}

            <div className="flex items-center justify-between rounded-2xl border border-wise-border p-4 text-xs">
              <span className="text-wise-muted">Card UUID</span>
              <span className="font-mono text-wise-ink">{inspectCard.id}</span>
            </div>
          </div>
        )}
      </OverlayModal>

      {/* Overlay 3: Authorization Receipt Details */}
      <OverlayModal
        open={receiptOpen && Boolean(lastAuth)}
        onClose={() => setReceiptOpen(false)}
        title="Authorization Receipt"
        subtitle={lastAuth ? `${lastAuth.network} network request ${lastAuth.network_auth_id}` : undefined}
        badge={
          lastAuth && (
            <span
              className={`rounded-full px-2.5 py-0.5 text-xs font-bold ${
                lastAuth.decision === "APPROVED"
                  ? "bg-wise-bright text-wise-forest"
                  : "bg-wise-danger-bg text-wise-danger"
              }`}
            >
              {lastAuth.decision} ({lastAuth.response_code})
            </span>
          )
        }
      >
        {lastAuth && (
          <div className="space-y-5">
            <dl className="grid grid-cols-2 gap-4 text-sm">
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Hold Reserved</dt>
                <dd className="mt-1 font-mono text-lg font-bold text-wise-forest tabular-nums">
                  {formatMinorUnits(lastAuth.hold_amount_minor, lastAuth.funding_currency || "USD")}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="flex items-center gap-1 text-xs text-wise-muted">
                  <span>2% Vol Buffer</span>
                  <Tooltip content="Added on cross-currency authorizations to absorb FX drift between auth and T+1 clearing.">
                    <Info className="h-3.5 w-3.5 cursor-help" />
                  </Tooltip>
                </dt>
                <dd className="mt-1 font-mono text-lg font-bold text-wise-amber tabular-nums">
                  {formatMinorUnits(lastAuth.volatility_buffer_minor, lastAuth.funding_currency || "USD")}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Customer FX Rate (50 bps)</dt>
                <dd className="mt-1 font-mono font-bold text-wise-ink tabular-nums">
                  {formatScaledRate(lastAuth.customer_rate_scaled)}
                </dd>
              </div>
              <div className="rounded-2xl border border-wise-border p-4">
                <dt className="text-xs text-wise-muted">Engine Latency</dt>
                <dd className="mt-1 font-mono font-bold text-wise-ink tabular-nums">
                  {lastAuth.duration_ms} ms
                </dd>
              </div>
            </dl>

            {lastAuth.decline_reason && (
              <div className="rounded-2xl border border-wise-danger/25 bg-wise-danger-bg p-4 text-xs text-wise-danger">
                <strong>Decline Reason:</strong> {lastAuth.decline_reason}
              </div>
            )}

            <div className="space-y-2 rounded-2xl border border-wise-border p-4 text-xs">
              <div className="flex items-center justify-between gap-4">
                <span className="text-wise-muted">Authorization ID</span>
                <span className="font-mono text-wise-ink">{lastAuth.authorization_id}</span>
              </div>
              <div className="flex items-center justify-between gap-4">
                <span className="text-wise-muted">State</span>
                <span className="font-mono font-semibold text-wise-ink">{lastAuth.status}</span>
              </div>
            </div>
          </div>
        )}
      </OverlayModal>
    </div>
  );
}
