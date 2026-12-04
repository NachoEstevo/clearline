# ADR-003: FX Pricing, Cumulative Partial-Capture Allocation, and Bridge Settlement

- **Status:** Accepted
- **Date:** 2026-12-04

## Context
Cross-currency card spend (e.g., EUR purchase funded from a USD corporate pocket) introduces three failure modes: (1) split-funding operational complexity across multiple pockets, (2) penny-amplification when rounding partial captures independently, and (3) per-currency zero-sum rejection when `customer_debit`, `fx_bridge`, and `fx_spread` are rounded separately.

## Decision
1. **Atomic Single-Pocket Fallback + 2% Volatility Buffer:** Select one funding pocket (`merchant currency -> org base currency -> fallback priority`) rather than split-funding across pockets. Reserve an extra 2% FX volatility buffer in `pending_debit_total` on cross-currency authorizations (released once at `FINAL` capture, reversal, or expiry).
2. **T0 Locked Customer Rate:** Persist `fx_quote_id`, `mid_rate_scaled`, `customer_rate_scaled`, `spread_bps`, ISO-4217 exponents, and `funding_account_id` on `card_authorizations`. Excess over-capture tips and unmatched forced-posts price at T+1 clearing rate.
3. **Exact `math/big` Scaling + Cumulative Partial-Capture Allocation:** Compute all conversions using `math/big.Int` with `10^(dst_exp - src_exp)` scaling. For partial capture $k$, allocate:
   $$\Delta_k = \text{alloc}(\text{cumulative\_captured}_k) - \sum_{i=1}^{k-1} \Delta_i$$
   so splitting a capture into $N$ pieces yields the exact same total debit and bridge legs as a single capture.
4. **Residual Rounding & P&L Separation:** Compute `customer_debit = ceilDiv(customer_rate)` and `fx_bridge = roundHalfEven(mid_rate)`, then set `fx_spread = customer_debit - fx_bridge` (routing zero-markup 1-unit remainders to `FX_ROUNDING_PNL`). When treasury executes the actual FX hedge, `FX_BRIDGE` zeroes out and execution slippage posts explicitly to `FX_EXECUTION_GAIN` or `FX_EXECUTION_LOSS`.

## Tradeoffs
Declines a swipe if no single pocket covers 100% of the transaction even when aggregate multi-currency value is sufficient; in exchange, every authorization maps deterministically to 1 pocket, 1 quote, and 1 auditable clearing trail.
