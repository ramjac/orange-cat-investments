package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRepoOpenAPISpec(t *testing.T) {
	specPath := filepath.Join("..", "..", "api", "openapi.yaml")
	var stdout, stderr bytes.Buffer
	if err := validateOpenAPI(specPath, &stdout, &stderr); err != nil {
		t.Fatalf("expected repo OpenAPI spec to pass validation, got error: %v\nstderr:\n%s", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "OpenAPI 3.1 specification contract validation: PASSED") {
		t.Fatalf("expected PASSED marker in stdout, got:\n%s", stdout.String())
	}
}

func TestValidateOpenAPIBytes_Cases(t *testing.T) {
	tests := []struct {
		name           string
		yaml           string
		wantErr        bool
		wantStdoutPart string
		wantStderrPart string
	}{
		{
			name:           "invalid yaml",
			yaml:           "openapi: [unclosed",
			wantErr:        true,
			wantStderrPart: "FATAL: Failed to parse YAML",
		},
		{
			name: "wrong openapi version",
			yaml: `
openapi: "3.0.3"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  /healthz:
    get:
      operationId: healthz
      responses:
        "200":
          description: ok
`,
			wantErr:        true,
			wantStderrPart: "Expected OpenAPI 3.1.x",
		},
		{
			name: "missing info title",
			yaml: `
openapi: "3.1.0"
info:
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  /healthz:
    get:
      operationId: healthz
      responses:
        "200":
          description: ok
`,
			wantErr:        true,
			wantStderrPart: "Missing info.title or info.version",
		},
		{
			name: "missing servers",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
paths:
  /healthz:
    get:
      operationId: healthz
      responses:
        "200":
          description: ok
`,
			wantErr:        true,
			wantStderrPart: "No servers defined",
		},
		{
			name: "server missing /api/v1 suffix",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/v2
paths:
  /healthz:
    get:
      operationId: healthz
      responses:
        "200":
          description: ok
`,
			wantErr:        true,
			wantStderrPart: "does not enforce standardized '/api/v1' prefix",
		},
		{
			name: "empty paths",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths: {}
`,
			wantErr:        true,
			wantStderrPart: "No paths defined",
		},
		{
			name: "path missing leading slash",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  healthz:
    get:
      operationId: healthz
      responses:
        "200":
          description: ok
`,
			wantErr:        true,
			wantStderrPart: "must begin with '/'",
		},
		{
			name: "forbidden hardware keyword",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  /facilities/collar/status:
    get:
      operationId: getCollar
      responses:
        "200":
          description: ok
`,
			wantErr:        true,
			wantStderrPart: "Obsolete hardware keyword 'collar'",
		},
		{
			name: "path with non-method parameters list and valid get",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  /items/{id}:
    parameters:
      - name: id
        in: path
        required: true
    get:
      operationId: getItem
      responses:
        "200":
          description: ok
`,
			wantErr:        false,
			wantStdoutPart: "1 unique paths with 1 operations",
		},
		{
			name: "path with no valid http methods",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  /items/{id}:
    parameters:
      - name: id
        in: path
`,
			wantErr:        true,
			wantStderrPart: "has no valid HTTP methods",
		},
		{
			name: "operation missing responses",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  /items:
    get:
      operationId: listItems
`,
			wantErr:        true,
			wantStderrPart: "has no responses defined",
		},
		{
			name: "operation missing operationId warns and passes",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  /items:
    get:
      responses:
        "200":
          description: ok
`,
			wantErr:        false,
			wantStdoutPart: "WARNING: Operation GET /items is missing operationId",
		},
		{
			name: "duplicate path key",
			yaml: `
openapi: "3.1.0"
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.oci.local/api/v1
paths:
  /items:
    get:
      operationId: listItems1
      responses:
        "200":
          description: ok
  /items:
    get:
      operationId: listItems2
      responses:
        "200":
          description: ok
`,
			wantErr:        true,
			wantStderrPart: "already defined",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := validateOpenAPIBytes([]byte(tc.yaml), &stdout, &stderr)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil; stdout:\n%s", stdout.String())
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v; stderr:\n%s", err, stderr.String())
			}
			if tc.wantStdoutPart != "" && !strings.Contains(stdout.String(), tc.wantStdoutPart) {
				t.Errorf("stdout missing %q:\n%s", tc.wantStdoutPart, stdout.String())
			}
			if tc.wantStderrPart != "" && !strings.Contains(stderr.String(), tc.wantStderrPart) {
				t.Errorf("stderr missing %q:\n%s", tc.wantStderrPart, stderr.String())
			}
		})
	}
}
