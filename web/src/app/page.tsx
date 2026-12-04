"use client";

import React, { useCallback, useEffect, useState } from "react";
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

export default function OperatorConsolePage() {
  const [activeTab, setActiveTab] = useState<ActiveTab>("treasury");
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

  const handleScenarioResult = useCallback((rep: ScenarioReportDTO) => {
    setScenarioResults((prev) => ({ ...prev, [rep.scenario]: rep }));
    setLastScenarioId(rep.scenario);
  }, []);

  const notify = useCallback((msg: string, tone: "ok" | "error" = "ok") => {
    setBanner({ msg, tone });
  }, []);

  const refreshAll = useCallback(async () => {
    const settled = await Promise.allSettled([
      api.getInvariants(),
      api.getAccounts(),
      api.getCards(),
      api.getAuthorizations(40),
      api.getLedgerTransactions(25),
      api.getClearingBatches(),
      api.getBreaks(),
      api.getWebhookDeliveries(40),
      api.getWebhookReceipts(40),
      api.getWebhookOutage(),
    ]);

    const firstRejected = settled.find((r) => r.status === "rejected");
    if (settled[0].status === "fulfilled") setReport(settled[0].value);
    if (settled[1].status === "fulfilled") setAccounts(settled[1].value.items);
    if (settled[2].status === "fulfilled") setCards(settled[2].value.items);
    if (settled[3].status === "fulfilled") setAuthorizations(settled[3].value.items);
    if (settled[4].status === "fulfilled") setTransactions(settled[4].value.items);
    if (settled[5].status === "fulfilled") setBatches(settled[5].value.items);
    if (settled[6].status === "fulfilled") {
      setBreaks(settled[6].value.items);
      setBreaksLoaded(true);
    } else {
      setBreaksLoaded(false);
    }
    if (settled[7].status === "fulfilled") setDeliveries(settled[7].value.items);
    if (settled[8].status === "fulfilled") setReceipts(settled[8].value.items);
    if (settled[9].status === "fulfilled") setOutageActive(settled[9].value.outage);

    if (firstRejected && firstRejected.status === "rejected") {
      const reason = firstRejected.reason;
      setApiError(reason instanceof Error ? reason.message : "Failed to load one or more Clearline endpoints");
    } else {
      setApiError(null);
    }
  }, []);

  const handleVerify = useCallback(async () => {
    setVerifying(true);
    try {
      const res = await api.verifyInvariants();
      setReport(res);
    } catch (err) {
      setApiError(err instanceof Error ? err.message : "Verification error");
    } finally {
      setVerifying(false);
    }
  }, []);

  useEffect(() => {
    void refreshAll();
    const timer = setInterval(() => {
      void refreshAll();
    }, 5000);
    return () => clearInterval(timer);
  }, [refreshAll]);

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
        onRefreshAll={refreshAll}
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
            onRefresh={refreshAll}
            onNotify={notify}
          />
        )}

        {activeTab === "ledger" && (
          <LedgerTraceView
            authorizations={authorizations}
            transactions={transactions}
            onRefresh={refreshAll}
            onNotify={notify}
          />
        )}

        {activeTab === "clearing" && (
          <ClearingReconView
            batches={batches}
            breaks={breaks}
            breaksLoaded={breaksLoaded}
            onRefresh={refreshAll}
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
            onRefresh={refreshAll}
            onNotify={notify}
          />
        )}
      </main>
    </div>
  );
}
