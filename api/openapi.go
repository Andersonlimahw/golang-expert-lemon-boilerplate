// Package api embeds the versioned OpenAPI contract served at /v3/api-docs.
package api

import (
	_ "embed"
	"encoding/json"
	"fmt"

	"go.yaml.in/yaml/v3"
)

//go:embed openapi.yaml
var specYAML []byte

// YAML returns the OpenAPI document as authored.
func YAML() []byte { return specYAML }

// JSON returns the OpenAPI document converted to JSON.
func JSON() ([]byte, error) {
	var document map[string]any
	if err := yaml.Unmarshal(specYAML, &document); err != nil {
		return nil, fmt.Errorf("api: parse OpenAPI YAML: %w", err)
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, fmt.Errorf("api: encode OpenAPI JSON: %w", err)
	}
	return encoded, nil
}
