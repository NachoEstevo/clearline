# Double-Entry Posting Rules & Worked Journals

All monetary amounts below are expressed in **integer minor units** (`BIGINT`). Every journal transaction (`ledger_transactions`) must satisfy **per-currency zero-sum conservation** (`SUM(DEBIT) == SUM(CREDIT)` for each currency independently) and contain at least two legs.

---

## 1. Domestic Authorization Hold & Exact Capture (`$80.00`)

### T+0: Authorization Approved (`$80.00` against `$100.00` USD pocket)
- **Posted Ledger Writes:** **None** (Option A operational hold).
- **Operational State:**
  - `card_authorizations`: `authorized_amount_minor = 8000`, `remaining_hold_amount_minor = 8000`, `status = 'AUTHORIZED'`.
  - `account_balances (2010:CUST_OPERATING:acme:USD)`: `posted_credit_total = 10000`, `pending_debit_total = 8000` (`available = 2000`).

### T+1: Exact Clearing Presentment (`CLR-1001`, `$80.00`, Issuer Interchange `$1.40`)
- Release hold (`remaining_hold_amount_minor: 8000 -> 0`, `status = 'CLEARED'`, `pending_debit_total -= 8000`).
- **Journal `JRN-1001` (Sealed Atomically):**

| Leg | Account | Currency | Direction | Minor Units | Notes |
| :---: | :--- | :---: | :---: | ---: | :--- |
| 1 | `2010:CUST_OPERATING:acme:USD` | `USD` | `DEBIT` | `8000` | Settles customer deposit liability (`$80.00`) |
| 2 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:USD` | `USD` | `CREDIT` | `8000` | Gross obligation owed to Visa |
| 3 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:USD` | `USD` | `DEBIT` | `140` | Netted issuer interchange deduction (`$1.40`) |
| 4 | `4110:INTERCHANGE_REVENUE:USD` | `USD` | `CREDIT` | `140` | Recognizes issuer interchange revenue |

- **Per-Currency Proof:** `USD: DR (8000 + 140 = 8140) == CR (8000 + 140 = 8140)`. Net `CARD_SETTLEMENT_PAYABLE` owed = `7860` (`$78.60`).

---

## 2. Cross-Currency EUR Purchase Funded from USD + Cumulative Partial Captures + FX Close

**Scenario:** Cardholder spends **€100.00** (`10000` EUR, exp `2`) funded from `USD` (exp `2`).
- Mid-market quote at T0: `1 EUR = 1.10001000 USD` (`mid_rate_scaled = 110001000`).
- Platform markup: `50 bps` -> `customer_rate_scaled = ceil(110001000 * 10050 / 10000) = 110551005`.
- Locked T0 full customer equivalent: `ceil(10000 * 110551005 / 10^8) = 11056` (`$110.56`).
- **2% FX Volatility Availability Buffer:** `ceil(11056 * 200 / 10000) = 222` (`$2.22`).
- **T+0 Operational Hold:** `remaining_hold_amount_minor = 11056 + 222 = 11278` (`$112.78`).

### T+1a: Partial Capture #1 (`PARTIAL`, `€40.00` = `4000` EUR)
Cumulative allocation at `cum_eur = 4000`:
- `cum_cust_usd = ceil(4000 * 110551005 / 10^8) = 4423` (`$44.23`).
- `cum_bridge_usd = roundHalfEven(4000 * 110001000 / 10^8) = 4400` (`$44.00`).
- `cum_spread_usd = 4423 - 4400 = 23` (`$0.23`).
- Hold decremented by `4423` (`remaining_hold_amount_minor = 11278 - 4423 = 6855`; the `$2.22` buffer remains held until `FINAL`).

| Leg | Account | Currency | Direction | Minor Units | Notes |
| :---: | :--- | :---: | :---: | ---: | :--- |
| 1 | `2010:CUST_OPERATING:acme:USD` | `USD` | `DEBIT` | `4423` | Partial capture #1 customer debit |
| 2 | `2900:FX_BRIDGE:USD` | `USD` | `CREDIT` | `4400` | Mid-rate USD owed to FX bridge |
| 3 | `4010:FX_SPREAD_REVENUE:USD` | `USD` | `CREDIT` | `23` | Exact residual markup (`4423 - 4400`) |
| 4 | `2900:FX_BRIDGE:EUR` | `EUR` | `DEBIT` | `4000` | EUR sourced from FX bridge |
| 5 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:EUR` | `EUR` | `CREDIT` | `4000` | EUR owed to Visa |

- **Per-Currency Proof:** `USD: DR 4423 == CR (4400 + 23 = 4423)`; `EUR: DR 4000 == CR 4000`.

### T+1b: Partial Capture #2 (`FINAL`, `€60.00` = `6000` EUR; Cumulative = `€100.00`)
Cumulative allocation at `cum_eur = 10000`:
- `cum_cust_usd = 11056` -> **delta = `11056 - 4423 = 6633`** (`$66.33`).
- `cum_bridge_usd = 11000` -> **delta = `11000 - 4400 = 6600`** (`$66.00`).
- **delta spread = `6633 - 6600 = 33`** (`$0.33`). *(Total customer debit = `4423 + 6633 = 11056` — identical to single-shot capture; zero rounding amplification.)*
- Release **entire** remaining hold (`6855 -> 0`), freeing the `$2.22` volatility buffer once.

| Leg | Account | Currency | Direction | Minor Units | Notes |
| :---: | :--- | :---: | :---: | ---: | :--- |
| 1 | `2010:CUST_OPERATING:acme:USD` | `USD` | `DEBIT` | `6633` | Final capture delta |
| 2 | `2900:FX_BRIDGE:USD` | `USD` | `CREDIT` | `6600` | Remaining mid-rate USD to bridge |
| 3 | `4010:FX_SPREAD_REVENUE:USD` | `USD` | `CREDIT` | `33` | Exact residual markup |
| 4 | `2900:FX_BRIDGE:EUR` | `EUR` | `DEBIT` | `6000` | Remaining EUR sourced from bridge |
| 5 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:EUR` | `EUR` | `CREDIT` | `6000` | Remaining EUR owed to Visa |

- **Zero-Markup Rounding Edge Case:** If `spread_bps = 0` and `ceilDiv` produces `$10.01` (`1001`) while `roundHalfEven(mid)` produces `$10.00` (`1000`), `FX_SPREAD_REVENUE` stays `0` and the `1` minor unit books explicitly to `CR 5030:FX_ROUNDING_PNL:USD 1`.

### T+2: Treasury FX Hedge Fill Closing `FX_BRIDGE` (Actual Fill `1.1025` = `$110.25` for `€100.00`)
| Leg | Account | Currency | Direction | Minor Units | Notes |
| :---: | :--- | :---: | :---: | ---: | :--- |
| 1 | `2900:FX_BRIDGE:USD` | `USD` | `DEBIT` | `11000` | Closes `FX_BRIDGE:USD` to `0` |
| 2 | `5020:FX_EXECUTION_LOSS:USD` | `USD` | `DEBIT` | `25` | `$0.25` adverse drift vs T0 mid (`11025 - 11000`) |
| 3 | `1010:FBO_CASH:USD` | `USD` | `CREDIT` | `11025` | USD wired to FX liquidity provider |
| 4 | `1010:FBO_CASH:EUR` | `EUR` | `DEBIT` | `10000` | EUR received into EUR FBO |
| 5 | `2900:FX_BRIDGE:EUR` | `EUR` | `CREDIT` | `10000` | Closes `FX_BRIDGE:EUR` to `0` |

- **Per-Currency Proof:** `USD: DR (11000 + 25 = 11025) == CR 11025`; `EUR: DR 10000 == CR 10000`. Both bridge accounts equal `0`.

---

## 3. Over-Capture / Late Presentment Exceeding Balance (FBO Safeguarding)

**Scenario:** Customer has `$30.00` (`3000`) in `CUST_OPERATING` and `$0.00` held (expired hold or tip over-capture). A mandatory `$40.00` (`4000`) Visa clearing arrives.

### Step A: Customer Deposit Floored at `$0.00` + Overdraft Receivable
| Leg | Account | Currency | Direction | Minor Units | Notes |
| :---: | :--- | :---: | :---: | ---: | :--- |
| 1 | `2010:CUST_OPERATING:acme:USD` | `USD` | `DEBIT` | `3000` | Consumes remaining balance; **never drops below `0`** |
| 2 | `1210:CUST_OVERDRAFT_RECEIVABLE:acme:USD` | `USD` | `DEBIT` | `1000` | Records `$10.00` customer shortfall receivable |
| 3 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:USD` | `USD` | `CREDIT` | `4000` | Full mandatory obligation owed to Visa |

### Step B: Issuer FBO Safeguarding Funding (`$10.00`)
To prevent Visa's `$40.00` wire from pulling `$10.00` out of other customers' FBO cash, the issuer funds FBO from `ISSUER_OPERATING_CASH`:

| Leg | Account | Currency | Direction | Minor Units | Notes |
| :---: | :--- | :---: | :---: | ---: | :--- |
| 1 | `1010:FBO_CASH:USD` | `USD` | `DEBIT` | `1000` | Replenishes FBO cash before daily Visa wire |
| 2 | `1020:ISSUER_OPERATING_CASH:USD` | `USD` | `CREDIT` | `1000` | Funded from corporate issuer operating account |

- **Per-Currency Proof:** `USD Step A: 4000 == 4000`; `USD Step B: 1000 == 1000`. Customer deposits remain 100% safeguarded.

---

## 4. Duplicate Presentment (Replay vs. Separately Evidenced Charge)

- **Case A — Re-transmitted File / Same Economic Event Replay:** `0` ledger entries posted (`DUPLICATE_IGNORED`).
- **Case B — Separately Evidenced Second Network Charge (`CLR-1005`, `$80.00`):** Included in `declared_net` and the Visa settlement wire, so it **must** book to `CARD_SETTLEMENT_PAYABLE` without double-charging the customer:

| Leg | Account | Currency | Direction | Minor Units | Notes |
| :---: | :--- | :---: | :---: | ---: | :--- |
| 1 | `1220:DISPUTE_RECEIVABLE:VISA:USD` | `USD` | `DEBIT` | `8000` | Claim against Visa for duplicate presentment |
| 2 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:USD` | `USD` | `CREDIT` | `8000` | Matches Visa's daily wire claim |

---

## 5. Unmatched Forced-Post (`RECON_SUSPENSE`) & HITL Resolution

### Ingestion (`$50.00` unmatched clearing record -> `suspense_items` created)
| Leg | Account | Currency | Direction | Minor Units |
| :---: | :--- | :---: | :---: | ---: |
| 1 | `2990:RECON_SUSPENSE:USD` | `USD` | `DEBIT` | `5000` |
| 2 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:USD` | `USD` | `CREDIT` | `5000` |

### HITL Resolution (`POST_TO_CARDHOLDER`, optimistic `version` check passes)
| Leg | Account | Currency | Direction | Minor Units |
| :---: | :--- | :---: | :---: | ---: |
| 1 | `2010:CUST_OPERATING:acme:USD` | `USD` | `DEBIT` | `5000` |
| 2 | `2990:RECON_SUSPENSE:USD` | `USD` | `CREDIT` | `5000` |

- `RECON_SUSPENSE:USD` returns to `0`, `suspense_items.remaining_amount` transitions `5000 -> 0`, and `audit_events` links the compensating `journal_transaction_id`.

---

## 6. Merchant Refund (`CLR-1006`, `$25.00` Credit, Interchange Reversal `$0.44`)

| Leg | Account | Currency | Direction | Minor Units | Notes |
| :---: | :--- | :---: | :---: | ---: | :--- |
| 1 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:USD` | `USD` | `DEBIT` | `2500` | Reduces net payable owed to Visa |
| 2 | `2010:CUST_OPERATING:acme:USD` | `USD` | `CREDIT` | `2500` | Credits cardholder operating pocket |
| 3 | `4110:INTERCHANGE_REVENUE:USD` | `USD` | `DEBIT` | `44` | Reverses proportional interchange revenue |
| 4 | `2110:CARD_SETTLEMENT_PAYABLE:VISA:USD` | `USD` | `CREDIT` | `44` | Net payable offset |

- **Per-Currency Proof:** `USD: DR (2500 + 44 = 2544) == CR (2500 + 44 = 2544)`. Net payable reduction = `2500 - 44 = 2456` (`$24.56`), matching [`testdata/network/sample-clearing-batch.json`](../testdata/network/sample-clearing-batch.json).
