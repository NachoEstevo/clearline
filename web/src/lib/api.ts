export const API_BASE =
  process.env.NEXT_PUBLIC_API_URL?.replace(/\/+$/, "") || "http://127.0.0.1:8080";

export interface InvariantCheck {
  id: string;
  name: string;
  passed: boolean;
  violations: number;
  detail: string;
}

export interface InvariantAuditReport {
  passed: boolean;
  total_checks: number;
  duration_ms: number;
  verified_at: string;
  checks: InvariantCheck[];
}

export interface AccountDTO {
  id: string;
  code: string;
  organization_id?: string;
  category: string;
  normal_balance: string;
  currency: string;
  is_system_account: boolean;
  status: string;
  posted_minor: string;
  pending_debit_minor: string;
  available_minor: string;
  version: number;
}

export interface CardDTO {
  id: string;
  organization_id: string;
  cardholder_name: string;
  last4: string;
  base_currency: string;
  fallback_currencies: string[];
  limit_currency: string;
  per_tx_limit_minor: string;
  daily_limit_minor: string;
  monthly_limit_minor: string;
  blocked_mccs: string[];
  blocked_countries: string[];
  status: string;
  created_at: string;
}

export interface AuthorizationItem {
  id: string;
  network: string;
  network_auth_id: string;
  card_id: string;
  merchant_id: string;
  mcc: string;
  merchant_country: string;
  decision: string;
  status: string;
  response_code: string;
  decline_reason?: string;
  auth_code?: string;
  merchant_amount_minor: string;
  merchant_currency: string;
  funding_currency?: string;
  authorized_amount_minor: string;
  remaining_hold_amount_minor: string;
  captured_merchant_amount_minor: string;
  volatility_buffer_minor: string;
  customer_rate_scaled: string;
  expires_at: string;
  created_at: string;
}

export interface AuthResponseDTO {
  authorization_id: string;
  network: string;
  network_auth_id: string;
  card_id: string;
  decision: string;
  status: string;
  response_code: string;
  decline_reason?: string;
  auth_code?: string;
  funding_account_id?: string;
  funding_currency: string;
  hold_amount_minor: string;
  volatility_buffer_minor: string;
  customer_rate_scaled: string;
  idempotent_replayed: boolean;
  duration_ms: number;
}

export interface LedgerLegDTO {
  account_id: string;
  account_code: string;
  currency: string;
  direction: "DEBIT" | "CREDIT";
  amount_minor: string;
}

export interface LedgerTransactionDTO {
  id: string;
  idempotency_key?: string;
  transaction_type: string;
  reference_type: string;
  reference_id: string;
  sealed: boolean;
  reverses_transaction_id?: string;
  posted_at: string;
  legs: LedgerLegDTO[];
}

export interface ClearingBatchDTO {
  id: string;
  batch_id: string;
  network: string;
  settlement_date: string;
  settlement_currency: string;
  record_count: number;
  declared_net_settlement_minor: string;
  posted_net_settlement_minor: string;
  excluded_net_settlement_minor: string;
  status: string;
  finalized_at?: string;
  created_at: string;
}

export interface ClearingBatchSummaryDTO {
  batch_uuid: string;
  batch_id: string;
  status: string;
  total_records: number;
  processed_this_run: number;
  remaining_staged: number;
  matched_count: number;
  suspended_count: number;
  duplicate_count: number;
  breaks_opened: number;
  posted_net_settlement_minor: string;
  declared_net_settlement_minor: string;
}

export interface ThreeWayReportDTO {
  batch_id: string;
  advice_id: string;
  statement_id: string;
  currency: string;
  value_date: string;
  ledger_posted_net_minor: string;
  advice_net_wire_minor: string;
  bank_wire_minor: string;
  matched: boolean;
  ledger_vs_advice_delta_minor: string;
  advice_vs_bank_delta_minor: string;
  mismatch_reasons?: string[];
}

export interface BreakItemDTO {
  id: string;
  break_code: string;
  severity: string;
  status: string;
  currency: string;
  variance_amount_minor: string;
  clearing_record_id?: string;
  suspense_item_id?: string;
  suspense_remaining_minor?: string;
  organization_id?: string;
  version: number;
  created_at: string;
  idempotent_replayed?: boolean;
}

export interface WebhookDeliveryDTO {
  id: string;
  outbox_event_id: string;
  endpoint_id: string;
  event_type: string;
  url: string;
  status: string;
  attempt_count: number;
  next_attempt_at: string;
  last_http_code?: number;
  last_error?: string;
  delivered_at?: string;
  created_at: string;
}

export interface MockReceiptDTO {
  id: string;
  event_id: string;
  event_type: string;
  signature_verified: boolean;
  delivery_count: number;
  payload: unknown;
  received_at: string;
}

export interface ScenarioReportDTO {
  scenario: string;
  passed: boolean;
  summary: string;
  invariants_passed: boolean;
  invariant_checks: number;
  duration_ms: number;
  metrics: Record<string, unknown>;
}

export class ApiError extends Error {
  status: number;
  code: string;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, {
    ...init,
    cache: "no-store",
    headers: {
      "Content-Type": "application/json",
      ...(init?.headers || {}),
    },
  });
  const text = await res.text();
  let data: unknown = {};
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      if (res.ok) {
        throw new ApiError(res.status, "INVALID_RESPONSE", "Expected JSON response from Clearline API");
      }
      data = { message: text };
    }
  }
  if (!res.ok) {
    const errObj = data as { code?: string; message?: string; error?: string };
    throw new ApiError(
      res.status,
      errObj.code || `HTTP_${res.status}`,
      errObj.message || errObj.error || `Request failed with status ${res.status}`,
    );
  }
  return data as T;
}

export const api = {
  getInvariants: () => request<InvariantAuditReport>("/v1/invariants"),
  verifyInvariants: () => request<InvariantAuditReport>("/v1/invariants/verify", { method: "POST" }),
  getAccounts: (organizationId?: string, limit = 100) => {
    const params = new URLSearchParams({ limit: String(limit) });
    if (organizationId) params.set("organization_id", organizationId);
    return request<{ items: AccountDTO[] }>(`/v1/accounts?${params.toString()}`);
  },
  getCards: (organizationId?: string, limit = 100) => {
    const params = new URLSearchParams({ limit: String(limit) });
    if (organizationId) params.set("organization_id", organizationId);
    return request<{ items: CardDTO[] }>(`/v1/cards?${params.toString()}`);
  },
  setCardStatus: (cardId: string, status: string) =>
    request<{ card_id: string; status: string }>(`/v1/cards/${cardId}/status`, {
      method: "POST",
      body: JSON.stringify({ status }),
    }),
  getAuthorizations: (limit = 40) => request<{ items: AuthorizationItem[] }>(`/v1/authorizations?limit=${limit}`),
  authorize: (
    idemKey: string,
    payload: {
      network: string;
      network_auth_id: string;
      card_id: string;
      merchant_id: string;
      mcc: string;
      merchant_country: string;
      merchant_amount_minor: string;
      merchant_currency: string;
    },
  ) =>
    request<AuthResponseDTO>("/v1/authorizations", {
      method: "POST",
      headers: { "Idempotency-Key": idemKey },
      body: JSON.stringify(payload),
    }),
  reverseAuth: (authId: string) =>
    request<{ authorization_id: string; new_status: string; released_minor: string }>(`/v1/authorizations/${authId}/reverse`, {
      method: "POST",
    }),
  fastForwardExpiry: (authId: string) =>
    request<{ authorization_id: string; fast_forwarded: boolean }>(`/v1/authorizations/${authId}/fast-forward-expiry`, {
      method: "POST",
    }),
  expireHolds: () =>
    request<{ expired_count: number }>("/v1/authorizations/expire", { method: "POST" }),
  getLedgerTransactions: (limit = 25) =>
    request<{ items: LedgerTransactionDTO[] }>(`/v1/ledger/transactions?limit=${limit}`),
  getClearingBatches: () => request<{ items: ClearingBatchDTO[] }>("/v1/clearing/batches"),
  ingestClearingBatch: (payload: unknown, stopAfterLine?: number) =>
    request<ClearingBatchSummaryDTO>(
      `/v1/clearing/batches${stopAfterLine ? `?stop_after_line=${stopAfterLine}` : ""}`,
      { method: "POST", body: JSON.stringify(payload) },
    ),
  reconcileThreeWay: (payload: unknown) =>
    request<ThreeWayReportDTO>("/v1/reconciliation/three-way", {
      method: "POST",
      body: JSON.stringify(payload),
    }),
  getBreaks: (status = "", limit = 100) => {
    const params = new URLSearchParams({ limit: String(limit) });
    if (status) params.set("status", status);
    return request<{ items: BreakItemDTO[] }>(`/v1/reconciliation/breaks?${params.toString()}`);
  },
  resolveBreak: (
    breakId: string,
    idemKey: string,
    payload: { action: string; expected_version: number; actor_id: string; reason_code: string; note?: string },
  ) =>
    request<BreakItemDTO>(`/v1/reconciliation/breaks/${breakId}/resolve`, {
      method: "POST",
      headers: { "Idempotency-Key": idemKey },
      body: JSON.stringify(payload),
    }),
  getWebhookDeliveries: (limit = 40) =>
    request<{ items: WebhookDeliveryDTO[] }>(`/v1/webhooks/deliveries?limit=${limit}`),
  replayDelivery: (deliveryId: string) =>
    request<{ delivery_id: string; status: string }>(`/v1/webhooks/deliveries/${deliveryId}/replay`, {
      method: "POST",
    }),
  getWebhookReceipts: (limit = 40) =>
    request<{ items: MockReceiptDTO[] }>(`/v1/webhooks/receipts?limit=${limit}`),
  pumpWebhooks: () =>
    request<{ fanned_out: number; claimed: number; delivered: number; retried: number; dead_lettered: number }>(
      "/v1/webhooks/pump",
      { method: "POST" },
    ),
  getWebhookOutage: () => request<{ outage: boolean }>("/v1/lab/webhook-outage"),
  setWebhookOutage: (outage: boolean) =>
    request<{ outage: boolean }>("/v1/lab/webhook-outage", {
      method: "POST",
      body: JSON.stringify({ outage }),
    }),
  runScenario: (scenario: string) =>
    request<ScenarioReportDTO>(`/v1/lab/run/${scenario}`, { method: "POST" }),
};
