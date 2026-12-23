package envelope_test

import (
	"encoding/json"
	"testing"

	"github.com/orange-cat-investments/oci/pkg/envelope"
)

func FuzzEventEnvelopeJSON(f *testing.F) {
	f.Add(`{"event_id":"01946a4b-0000-7000-8000-000000000000","event_type":"events.investment.trade_executed.v1","occurred_at":"2026-12-21T10:00:00Z","correlation_id":"4bf92f3577b34da6a3ce929d0e0e4736","payload":{"order_id":"o-1","customer_id":"c-1","customer_email":"a@b.c","portfolio_id":"p-1","symbol":"CAT","side":"buy","quantity":1.5,"price":10,"status":"filled","executed_at":"2026-12-21T10:00:00Z"}}`)
	f.Add(`{"event_id":"","event_type":"","occurred_at":"not-a-time","correlation_id":"","payload":{}}`)
	f.Add(`{"event_id":123,"event_type":true,"payload":{"quantity":"many"}}`)
	f.Add(``)
	f.Add(`null`)
	f.Add(`{"payload":null}`)

	f.Fuzz(func(t *testing.T, data string) {
		var env envelope.EventEnvelope[envelope.TradeExecutedPayload]
		if err := json.Unmarshal([]byte(data), &env); err != nil {
			return
		}
		// A successfully decoded envelope must round-trip through Marshal
		// and Unmarshal without error and preserve the identity fields.
		out, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("marshal of decoded envelope failed: %v", err)
		}
		var again envelope.EventEnvelope[envelope.TradeExecutedPayload]
		if err := json.Unmarshal(out, &again); err != nil {
			t.Fatalf("re-unmarshal of marshaled envelope failed: %v", err)
		}
		if again.EventID != env.EventID || again.EventType != env.EventType || again.CorrelationID != env.CorrelationID {
			t.Fatalf("round-trip changed identity fields: %+v -> %+v", env, again)
		}
	})
}

func FuzzPayloadJSON(f *testing.F) {
	f.Add(`{"transfer_id":"t-1","customer_id":"c-1","portfolio_id":"p-1","amount_usd":100.5,"status":"settled","settled_at":"2026-12-21T10:00:00Z"}`)
	f.Add(`{"transfer_id":"t-1","customer_id":"c-1","portfolio_id":"p-1","amount_usd":100.5,"status":"settled","settled_at":"2026-12-21T10:00:00+15:00"}`)
	f.Add(`{"settled_at":"yesterday","amount_usd":"lots"}`)
	f.Add(`[]`)
	f.Add(`{"transfer_id":42}`)

	f.Fuzz(func(t *testing.T, data string) {
		var p envelope.ACHSettledPayload
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			return
		}
		out, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("marshal of decoded payload failed: %v", err)
		}
		var again envelope.ACHSettledPayload
		if err := json.Unmarshal(out, &again); err != nil {
			t.Fatalf("re-unmarshal of marshaled payload failed: %v", err)
		}
		if again.TransferID != p.TransferID || again.CustomerID != p.CustomerID || again.CustomerEmail != p.CustomerEmail || again.PortfolioID != p.PortfolioID || again.AmountUSD != p.AmountUSD || again.Status != p.Status || !again.SettledAt.Equal(p.SettledAt) {
			t.Fatalf("round-trip changed payload: %+v -> %+v", p, again)
		}
	})
}
