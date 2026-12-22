package branding_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/orange-cat-investments/oci/pkg/branding"
)

func FuzzLoadConfig(f *testing.F) {
	f.Add("organization:\n  legal_name: \"Orange Cat Investments LLC\"\nmodules:\n  enable_core_invest: true\n")
	f.Add("organization:\n  legal_name: [unclosed\n")
	f.Add("modules:\n  enable_core_invest: \"yes\"\n")
	f.Add("branding:\n  primary_color: 12345\n")
	f.Add("")
	f.Add("\x00\x01\x02 binary")

	f.Fuzz(func(t *testing.T, data string) {
		path := filepath.Join(t.TempDir(), "branding.yaml")
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatalf("write seed file: %v", err)
		}
		cfg, err := branding.LoadConfig(path)
		if err != nil {
			return
		}
		if cfg == nil {
			t.Fatal("LoadConfig returned nil config with nil error")
		}
	})
}
