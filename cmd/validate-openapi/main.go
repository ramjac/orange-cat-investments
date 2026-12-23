// Package main implements the OCI OpenAPI 3.1 contract validator CLI.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var forbiddenKeywords = []string{"collar", "perch", "feeder", "acoustic_events"}

var validHTTPMethods = map[string]bool{
	"get":    true,
	"post":   true,
	"put":    true,
	"delete": true,
	"patch":  true,
}

type openAPISpec struct {
	OpenAPI string                          `yaml:"openapi"`
	Info    openAPIInfo                     `yaml:"info"`
	Servers []openAPIServer                 `yaml:"servers"`
	Paths   map[string]map[string]yaml.Node `yaml:"paths"`
}

type openAPIInfo struct {
	Title   string `yaml:"title"`
	Version string `yaml:"version"`
}

type openAPIServer struct {
	URL string `yaml:"url"`
}

type openAPIOperation struct {
	OperationID string               `yaml:"operationId"`
	Responses   map[string]yaml.Node `yaml:"responses"`
}

func validateOpenAPI(filepath string, stdout, stderr io.Writer) error {
	_, _ = fmt.Fprintf(stdout, "--> Validating OpenAPI specification: %s\n", filepath)
	data, err := os.ReadFile(filepath) // #nosec G304 -- CLI-supplied path, local validation tool only
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "FATAL: Failed to parse YAML: %v\n", err)
		return err
	}
	return validateOpenAPIBytes(data, stdout, stderr)
}

func validateOpenAPIBytes(data []byte, stdout, stderr io.Writer) error {
	var spec openAPISpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		_, _ = fmt.Fprintf(stderr, "FATAL: Failed to parse YAML: %v\n", err)
		return err
	}

	// 1. Versioning check
	if !strings.HasPrefix(spec.OpenAPI, "3.1") {
		_, _ = fmt.Fprintf(stderr, "ERROR: Expected OpenAPI 3.1.x, got '%s'\n", spec.OpenAPI)
		return errors.New("invalid openapi version")
	}
	_, _ = fmt.Fprintf(stdout, "  [✓] OpenAPI version: %s\n", spec.OpenAPI)

	// 2. Info check
	if strings.TrimSpace(spec.Info.Title) == "" || strings.TrimSpace(spec.Info.Version) == "" {
		_, _ = fmt.Fprintln(stderr, "ERROR: Missing info.title or info.version")
		return errors.New("missing info.title or info.version")
	}
	_, _ = fmt.Fprintf(stdout, "  [✓] Title: %s, Version: %s\n", spec.Info.Title, spec.Info.Version)

	// 3. Server base URLs check (must enforce /api/v1)
	if len(spec.Servers) == 0 {
		_, _ = fmt.Fprintln(stderr, "ERROR: No servers defined")
		return errors.New("no servers defined")
	}
	for _, s := range spec.Servers {
		if !strings.HasSuffix(s.URL, "/api/v1") {
			_, _ = fmt.Fprintf(stderr, "ERROR: Server URL '%s' does not enforce standardized '/api/v1' prefix\n", s.URL)
			return errors.New("server url missing /api/v1 prefix")
		}
	}
	_, _ = fmt.Fprintf(stdout, "  [✓] Standardized /api/v1 server prefixes verified across %d servers\n", len(spec.Servers))

	// 4. Paths validation
	if len(spec.Paths) == 0 {
		_, _ = fmt.Fprintln(stderr, "ERROR: No paths defined in specification")
		return errors.New("no paths defined")
	}

	pathKeys := make([]string, 0, len(spec.Paths))
	for p := range spec.Paths {
		pathKeys = append(pathKeys, p)
	}
	sort.Strings(pathKeys)

	totalEndpoints := 0
	for _, path := range pathKeys {
		if !strings.HasPrefix(path, "/") {
			_, _ = fmt.Fprintf(stderr, "ERROR: Path '%s' must begin with '/'\n", path)
			return errors.New("path missing leading slash")
		}

		lowerPath := strings.ToLower(path)
		for _, kw := range forbiddenKeywords {
			if strings.Contains(lowerPath, kw) {
				_, _ = fmt.Fprintf(stderr, "ERROR: Obsolete hardware keyword '%s' found in path '%s'\n", kw, path)
				return errors.New("obsolete hardware keyword in path")
			}
		}

		pathItem := spec.Paths[path]
		methodKeys := make([]string, 0, len(pathItem))
		for m := range pathItem {
			methodKeys = append(methodKeys, m)
		}
		sort.Strings(methodKeys)

		methodsFound := 0
		for _, method := range methodKeys {
			if !validHTTPMethods[strings.ToLower(method)] {
				continue
			}

			var op openAPIOperation
			node := pathItem[method]
			if err := node.Decode(&op); err != nil {
				_, _ = fmt.Fprintf(stderr, "ERROR: Failed to parse operation %s %s: %v\n", strings.ToUpper(method), path, err)
				return err
			}

			methodsFound++
			totalEndpoints++

			if strings.TrimSpace(op.OperationID) == "" {
				_, _ = fmt.Fprintf(stdout, "WARNING: Operation %s %s is missing operationId\n", strings.ToUpper(method), path)
			}
			if len(op.Responses) == 0 {
				_, _ = fmt.Fprintf(stderr, "ERROR: Operation %s %s has no responses defined\n", strings.ToUpper(method), path)
				return errors.New("operation missing responses")
			}
		}

		if methodsFound == 0 {
			_, _ = fmt.Fprintf(stderr, "ERROR: Path '%s' has no valid HTTP methods\n", path)
			return errors.New("path has no valid http methods")
		}
	}

	_, _ = fmt.Fprintf(stdout, "  [✓] Successfully validated %d unique paths with %d operations\n", len(spec.Paths), totalEndpoints)
	_, _ = fmt.Fprintln(stdout, "--> OpenAPI 3.1 specification contract validation: PASSED")
	return nil
}

func main() {
	filepath := "api/openapi.yaml"
	if len(os.Args) > 1 && strings.TrimSpace(os.Args[1]) != "" {
		filepath = os.Args[1]
	}
	if err := validateOpenAPI(filepath, os.Stdout, os.Stderr); err != nil {
		os.Exit(1)
	}
}
