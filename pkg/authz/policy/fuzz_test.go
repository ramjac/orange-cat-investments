package policy

import (
	"context"
	"encoding/json"
	"testing"
)

func FuzzEvaluateWorkforce(f *testing.F) {
	eng, err := NewEngine(context.Background())
	if err != nil {
		f.Skipf("policy engine init failed: %v", err)
	}
	f.Add(`{"action":"toggle_medical_hold","actor":{"id":"emp-1","role":"veterinary"},"resource":{"feline_id":"f-1"}}`)
	f.Add(`{"action":"delete_employee","actor":{"id":"emp-1","role":"employee"},"resource":{"employee_id":"emp-2"}}`)
	f.Add(`{"action":123,"actor":null,"resource":{}}`)
	f.Add(`{}`)
	f.Add(`not json`)

	f.Fuzz(func(t *testing.T, data string) {
		var in WorkforceInput
		if err := json.Unmarshal([]byte(data), &in); err != nil {
			return
		}
		decision, err := eng.EvaluateWorkforce(context.Background(), in)
		// Fail-closed invariant: any evaluation error must deny.
		if err != nil && decision.Allow {
			t.Fatalf("EvaluateWorkforce allowed on error for input %s", data)
		}
	})
}

func FuzzEvaluateTrading(f *testing.F) {
	eng, err := NewEngine(context.Background())
	if err != nil {
		f.Skipf("policy engine init failed: %v", err)
	}
	f.Add(`{"actor":{"id":"cust-1","role":"customer"},"account":{"status":"active","buying_power_usd":1000},"feline":{"feline_id":"f-1","emergency_medical_hold":false},"order":{"symbol":"CAT","side":"buy","quantity":1,"order_type":"market","estimated_notional_usd":10},"limits":{"max_order_notional_usd":10000}}`)
	f.Add(`{"actor":{"id":"cust-1","role":"customer"},"account":{"status":"suspended"},"order":{"symbol":"CAT","side":"buy","quantity":1,"estimated_notional_usd":999999}}`)
	f.Add(`{"order":{"side":"sell","quantity":-5}}`)
	f.Add(`{}`)
	f.Add(`{"actor":"garfield"}`)

	f.Fuzz(func(t *testing.T, data string) {
		var in TradingInput
		if err := json.Unmarshal([]byte(data), &in); err != nil {
			return
		}
		decision, err := eng.EvaluateTrading(context.Background(), in)
		if err != nil && decision.Allow {
			t.Fatalf("EvaluateTrading allowed on error for input %s", data)
		}
	})
}
