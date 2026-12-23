package waf

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func FuzzNewEngineDirectives(f *testing.F) {
	f.Add("SecRuleEngine On\nSecRule ARGS \"@rx (?i)<script>\" \"id:941100,phase:2,deny,status:403,tag:'attack-xss',msg:'XSS'\"\n")
	f.Add("SecRuleEngine DetectionOnly\nSecRule ARGS \"@rx (?i)\\bor\\s+1\\s*=\\s*1\" \"id:942100,phase:2,deny,status:403\"\n")
	f.Add("SecRule ARGS \"not-an-rx\" \"id:1\"\n")
	f.Add("SecRule ARGS \"@rx (unclosed\" \"id:1\"\n")
	f.Add("SecRuleEngine Bogus\n")
	f.Add("SecRule\n")
	f.Add("")
	f.Add("\n\nSecRuleEngine Off\n")

	f.Fuzz(func(t *testing.T, directives string) {
		eng, err := NewEngine(Config{Directives: directives})
		if err != nil {
			return
		}
		if eng == nil {
			t.Fatal("NewEngine returned nil engine with nil error")
		}
		// A successfully built engine must inspect requests without panicking.
		req := httptest.NewRequest(http.MethodGet, "/?q=<script>alert(1)</script>", nil)
		if _, err := eng.InspectRequest(req); err != nil {
			t.Fatalf("InspectRequest on built engine failed: %v", err)
		}
	})
}
