package snipeit

import (
	"encoding/json"
	"testing"
)

func FuzzTimestampUnmarshal(f *testing.F) {
	f.Add(`"2026-01-02T15:04:05Z"`)
	f.Add(`{"datetime":"2026-01-02 15:04:05"}`)
	f.Add(`{"datetime":"not-a-date"}`)
	f.Add(`null`)
	f.Add(`42`)
	f.Add(`""`)
	f.Add(`{"datetime":123}`)

	f.Fuzz(func(t *testing.T, data string) {
		var ts Timestamp
		_ = json.Unmarshal([]byte(data), &ts)
	})
}

func FuzzAssetAssignmentUnmarshal(f *testing.F) {
	f.Add(`{"id":7,"username":"u","name":"n","type":"user"}`)
	f.Add(`"42"`)
	f.Add(`null`)
	f.Add(`{"id":"seven"}`)
	f.Add(`[]`)
	f.Add(`{"id":7,"type":"App\\Models\\User"}`)

	f.Fuzz(func(t *testing.T, data string) {
		var a AssetAssignment
		if err := json.Unmarshal([]byte(data), &a); err == nil {
			// OwnerID must agree with the decoded shape.
			if a.ID != 0 && a.OwnerID() != a.ID {
				t.Fatalf("OwnerID() = %d, want decoded ID %d", a.OwnerID(), a.ID)
			}
		}
	})
}

func FuzzStatusLabelRefUnmarshal(f *testing.F) {
	f.Add(`{"id":3,"name":"Ready to Deploy"}`)
	f.Add(`"Ready to Deploy"`)
	f.Add(`null`)
	f.Add(`{"id":"three"}`)
	f.Add(`42`)

	f.Fuzz(func(t *testing.T, data string) {
		var s StatusLabelRef
		_ = json.Unmarshal([]byte(data), &s)
	})
}
