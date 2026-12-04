package main

import (
	"fmt"
	"os"
)

type scenario struct {
	ID          string
	Name        string
	Description string
}

var plannedScenarios = []scenario{
	{ID: "double-spend-storm", Name: "200x Double-Spend Concurrency Storm", Description: "200 parallel $100 swipes against $100 pocket -> 1 approved, 199 declined, 0 deadlocks"},
	{ID: "idempotency-race-tamper", Name: "Idempotency Race, Network Retry & Tamper", Description: "25 in-flight duplicates (409), network retry under new HTTP key, +1c tamper (422)"},
	{ID: "deadlock-torture", Name: "Opposing Auto-FX + Expiry Deadlock Torture", Description: "Concurrent EUR->USD and USD->EUR swipes racing expiry sweeper -> 0 PG 40P01"},
	{ID: "clearing-crash-3way", Name: "Resumable Mid-Batch Clearing & 3-Way Recon", Description: "Seeded T+1 chaos batch with simulated crash resume + 3-way FBO proof"},
	{ID: "webhook-crash-dedup", Name: "Outbox Post-Accept Crash & Receiver Dedup", Description: "Crash after receiver ACK before local DB ACK -> 2 deliveries, 1 receiver effect"},
	{ID: "invariant-audit", Name: "6-Query REPEATABLE READ SQL Invariant Audit", Description: "Atomic snapshot verification across GL, holds, FBO floor, suspense, and batches"},
}

func main() {
	cmd := "list"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}

	switch cmd {
	case "list":
		fmt.Println("Clearline Deterministic Chaos & Invariant Lab (Milestone 1-3 harness pending):")
		for _, s := range plannedScenarios {
			fmt.Printf("  - %-24s %s: %s\n", s.ID, s.Name, s.Description)
		}
	default:
		fmt.Fprintf(os.Stderr, "usage: lab <list>\n")
		os.Exit(2)
	}
}
