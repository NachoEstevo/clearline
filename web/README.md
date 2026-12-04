# Clearline Operator Console (Milestone 4)

Next.js 15 operator & demo console scheduled for Milestone 4.

## Visual Direction (Wise Design System)
Inspired by [Wise Design](https://wise.design/) and [Wise Brand](https://wise.design/brand):
- **Palette:** Crisp light financial surfaces (`#FFFFFF`, `#F2F5F7`), Forest Green (`#163300`) primary ink/headers, Bright Green (`#9FE870`) primary CTAs and passing invariant badges, clean neutral borders, and high-contrast semantic alerts (`#D03238` open breaks/overdrafts, `#C27803` pending holds).
- **Typography:** Bold geometric display headings paired with clean sans body text and strict `tabular-nums` monospace (`JetBrains Mono`) for every monetary amount, FX rate, ARN, and journal ID.

## Planned Views
1. **Treasury, Cards & POS Simulator:** Multi-currency pockets (`Posted`, `Pending`, `Available`, `Overdraft`), card controls, and interactive authorization simulator (including Time-Travel expiry trigger).
2. **Ledger Explorer & Lifecycle Trace:** Double-entry `DR/CR` journal viewer (`tabular-nums`) and full transaction timeline (`Auth -> Hold -> Clearing -> FX Drift P&L -> Journal -> Outbox`).
3. **Clearing & 3-Way Reconciliation Workbench:** Batch ingestion, 3-way tie-out (Ledger <-> Network Advice <-> Bank Wire), 5 canonical break classes, and HITL compensating journal preview.
4. **Chaos Lab & Outbox Console:** Live SSE execution of all deterministic chaos/crash scenarios, `REPEATABLE READ` 6-query invariant auditor, and webhook receiver outage/DLQ replay toggle.

Plus a **Persistent Global Invariant Strip** (`INVARIANTS 6/6 PASSING`) and a **Guided Demo Strip** pre-seeded with *Acme Global Treasury* data.
