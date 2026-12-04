"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import { CheckCircle2, AlertCircle, X } from "lucide-react";
import {
  api,
  type AccountDTO,
  type AuthorizationItem,
  type BreakItemDTO,
  type CardDTO,
  type ClearingBatchDTO,
  type InvariantAuditReport,
  type LedgerTransactionDTO,
  type MockReceiptDTO,
  type ScenarioReportDTO,
  type WebhookDeliveryDTO,
} from "@/lib/api";
import { InvariantStrip, type ActiveTab } from "@/components/InvariantStrip";
import { TreasuryPosView } from "@/components/TreasuryPosView";
import { LedgerTraceView } from "@/components/LedgerTraceView";
import { ClearingReconView } from "@/components/ClearingReconView";
import { ChaosOutboxView } from "@/components/ChaosOutboxView";

const DEFAULT_ORG_ID = "0193a000-0000-7000-8000-000000000001";
const POLL_INTERVAL_MS = 5000;

export default function OperatorConsolePage() {
  const [activeTab, setActiveTab] = useState<ActiveTab>("treasury");
  const [breakFilter, setBreakFilter] = useState<"OPEN" | "ALL">("OPEN");
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [verifying, setVerifying] = useState(false);

  const [report, setReport] = useState<InvariantAuditReport | null>(null);
  const [apiError, setApiError] = useState<string | null>(null);
  const [accounts, setAccounts] = useState<AccountDTO[]>([]);
  const [cards, setCards] = useState<CardDTO[]>([]);
  const [authorizations, setAuthorizations] = useState<AuthorizationItem[]>([]);
  const [transactions, setTransactions] = useState<LedgerTransactionDTO[]>([]);
  const [batches, setBatches] = useState<ClearingBatchDTO[]>([]);
  const [breaks, setBreaks] = useState<BreakItemDTO[]>([]);
  const [breaksLoaded, setBreaksLoaded] = useState(false);
  const [deliveries, setDeliveries] = useState<WebhookDeliveryDTO[]>([]);
  const [receipts, setReceipts] = useState<MockReceiptDTO[]>([]);
  const [outageActive, setOutageActive] = useState(false);
  const [scenarioResults, setScenarioResults] = useState<Record<string, ScenarioReportDTO>>({});
  const [lastScenarioId, setLastScenarioId] = useState<string | null>(null);
  const [banner, setBanner] = useState<{ msg: string; tone: "ok" | "error" } | null>(null);

  const seqRef = useRef(0);
  const activeTabRef = useRef<ActiveTab>(activeTab);
  const breakFilterRef = useRef<"OPEN" | "ALL">(breakFilter);
  const hasTreasuryRef = useRef(false);
  const inFlightRef = useRef(false);

  activeTabRef.current = activeTab;
  breakFilterRef.current = breakFilter;

  const handleScenarioResult = useCallback((rep: ScenarioReportDTO) => {
    setScenarioResults((prev) => ({ ...prev, [rep.scenario]: rep }));
    setLastScenarioId(rep.scenario);
  }, []);

  const notify = useCallback((msg: string, tone: "ok" | "error" = "ok") => {
    setBanner({ msg, tone });
  }, []);

  const fetchTabSlice = useCallback(
    async (tab: ActiveTab, brkFilter: "OPEN" | "ALL", includeTreasury = false) => {
      const seq = ++seqRef.current;
      const errors: unknown[] = [];

      const tasks: Promise<void>[] = [
        api
          .getInvariants()
          .then((res) => {
            if (seq === seqRef.current) setReport(res);
          })
          .catch((err) => {
            errors.push(err);
          }),
      ];

      if (tab === "treasury" || includeTreasury) {
        let accountsOK = false;
        let cardsOK = false;
        tasks.push(
          Promise.allSettled([
            api.getAccounts(DEFAULT_ORG_ID),
            api.getCards(DEFAULT_ORG_ID),
          ]).then(([accRes, cardRes]) => {
            if (seq !== seqRef.current) return;
            if (accRes.status === "fulfilled") {
              setAccounts(accRes.value.items);
              accountsOK = true;
            } else {
              errors.push(accRes.reason);
            }
            if (cardRes.status === "fulfilled") {
              setCards(cardRes.value.items);
              cardsOK = true;
            } else {
              errors.push(cardRes.reason);
            }
            if (accountsOK && cardsOK) {
              hasTreasuryRef.current = true;
            }
          }),
        );
      }

      if (tab === "ledger") {
        tasks.push(
          api
            .getAuthorizations(40)
            .then((res) => {
              if (seq === seqRef.current) setAuthorizations(res.items);
            })
            .catch((err) => {
              errors.push(err);
            }),
          api
            .getLedgerTransactions(25)
            .then((res) => {
              if (seq === seqRef.current) setTransactions(res.items);
            })
            .catch((err) => {
              errors.push(err);
            }),
        );
      }

      if (tab === "clearing") {
        const statusParam = brkFilter === "OPEN" ? "OPEN,INVESTIGATING" : "";
        tasks.push(
          api
            .getClearingBatches()
            .then((res) => {
              if (seq === seqRef.current) setBatches(res.items);
            })
            .catch((err) => {
              errors.push(err);
            }),
          api
            .getBreaks(statusParam, 100)
            .then((res) => {
              if (seq === seqRef.current) {
                setBreaks(res.items);
                setBreaksLoaded(true);
              }
            })
            .catch((err) => {
              if (seq === seqRef.current) setBreaksLoaded(false);
              errors.push(err);
            }),
        );
      }

      if (tab === "chaos") {
        tasks.push(
          api
            .getWebhookDeliveries(40)
            .then((res) => {
              if (seq === seqRef.current) setDeliveries(res.items);
            })
            .catch((err) => {
              errors.push(err);
            }),
          api
            .getWebhookReceipts(40)
            .then((res) => {
              if (seq === seqRef.current) setReceipts(res.items);
            })
            .catch((err) => {
              errors.push(err);
            }),
          api
            .getWebhookOutage()
            .then((res) => {
              if (seq === seqRef.current) setOutageActive(res.outage);
            })
            .catch((err) => {
              errors.push(err);
            }),
        );
      }

      await Promise.allSettled(tasks);
      if (seq !== seqRef.current) return;

      if (errors.length > 0) {
        const first = errors[0];
        setApiError(
          first instanceof Error ? first.message : "Failed to load one or more Clearline endpoints",
        );
      } else {
        setApiError(null);
      }
    },
    [],
  );

  const refreshActive = useCallback(async () => {
    await fetchTabSlice(activeTabRef.current, breakFilterRef.current, true);
  }, [fetchTabSlice]);

  const handleVerify = useCallback(async () => {
    const verifySeq = ++seqRef.current;
    setVerifying(true);
    try {
      const res = await api.verifyInvariants();
      if (verifySeq === seqRef.current) {
        setReport(res);
        setApiError(null);
      }
    } catch (err) {
      if (verifySeq === seqRef.current) {
        setApiError(err instanceof Error ? err.message : "Verification error");
      }
    } finally {
      setVerifying(false);
    }
  }, []);

  useEffect(() => {
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | null = null;
    inFlightRef.current = false;

    const scheduleNext = () => {
      if (cancelled || document.visibilityState === "hidden") return;
      if (timer) clearTimeout(timer);
      timer = setTimeout(() => {
        void runCycle(false);
      }, POLL_INTERVAL_MS);
    };

    const runCycle = async (force = false) => {
      if (cancelled || document.visibilityState === "hidden") return;
      if (inFlightRef.current && !force) return;
      inFlightRef.current = true;
      try {
        await fetchTabSlice(activeTab, breakFilter, !hasTreasuryRef.current);
      } finally {
        inFlightRef.current = false;
        scheduleNext();
      }
    };

    const handleVisibilityChange = () => {
      if (document.visibilityState === "hidden") {
        if (timer) {
          clearTimeout(timer);
          timer = null;
        }
      } else if (!inFlightRef.current) {
        void runCycle(false);
      }
    };

    void runCycle(true);
    document.addEventListener("visibilitychange", handleVisibilityChange);

    return () => {
      cancelled = true;
      if (timer) clearTimeout(timer);
      document.removeEventListener("visibilitychange", handleVisibilityChange);
    };
  }, [activeTab, breakFilter, fetchTabSlice]);

  return (
    <div className="min-h-screen overflow-x-clip bg-wise-canvas pb-20">
      <InvariantStrip
        activeTab={activeTab}
        onTabChange={setActiveTab}
        report={report}
        apiError={apiError}
        verifying={verifying}
        onVerify={handleVerify}
        drawerOpen={drawerOpen}
        onToggleDrawer={() => setDrawerOpen((v) => !v)}
        cards={cards}
        onRefreshAll={refreshActive}
        onScenarioResult={handleScenarioResult}
        onBanner={notify}
      />

      <main className="mx-auto max-w-6xl px-5 pt-8 sm:px-8">
        {banner && (
          <div
            role="status"
            className={`mb-7 flex items-center justify-between gap-3 rounded-2xl border px-4 py-3 text-sm font-medium shadow-xs ${
              banner.tone === "error"
                ? "border-wise-danger/25 bg-wise-danger-bg text-wise-danger"
                : "border-wise-forest/15 bg-wise-bright/35 text-wise-forest"
            }`}
          >
            <div className="flex min-w-0 items-center gap-2.5">
              {banner.tone === "error" ? (
                <AlertCircle className="h-4 w-4 shrink-0" />
              ) : (
                <CheckCircle2 className="h-4 w-4 shrink-0" />
              )}
              <span className="truncate">{banner.msg}</span>
            </div>
            <button
              type="button"
              onClick={() => setBanner(null)}
              aria-label="Dismiss notification"
              className="flex h-7 w-7 shrink-0 items-center justify-center rounded-full text-current/70 transition-colors hover:bg-black/5 hover:text-current"
            >
              <X className="h-3.5 w-3.5" />
            </button>
          </div>
        )}

        {activeTab === "treasury" && (
          <TreasuryPosView
            accounts={accounts}
            cards={cards}
            onRefresh={refreshActive}
            onNotify={notify}
          />
        )}

        {activeTab === "ledger" && (
          <LedgerTraceView
            authorizations={authorizations}
            transactions={transactions}
            onRefresh={refreshActive}
            onNotify={notify}
          />
        )}

        {activeTab === "clearing" && (
          <ClearingReconView
            batches={batches}
            breaks={breaks}
            breaksLoaded={breaksLoaded}
            statusFilter={breakFilter}
            onStatusFilterChange={setBreakFilter}
            onRefresh={refreshActive}
            onNotify={notify}
          />
        )}

        {activeTab === "chaos" && (
          <ChaosOutboxView
            deliveries={deliveries}
            receipts={receipts}
            outageActive={outageActive}
            scenarioResults={scenarioResults}
            activeScenarioId={lastScenarioId}
            onScenarioResult={handleScenarioResult}
            onRefresh={refreshActive}
            onNotify={notify}
          />
        )}
      </main>
    </div>
  );
}
