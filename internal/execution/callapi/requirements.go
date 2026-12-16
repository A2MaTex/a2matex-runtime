package callapi

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

// DecodeRequirements accepts only a nonempty, ordered, canonical declaration.
func DecodeRequirements(ctx context.Context, raw json.RawMessage) (*ir.NetworkRequirements, error) {
	invalid := func() (*ir.NetworkRequirements, error) { return nil, fmt.Errorf("invalid network requirements") }
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !exact(raw, "schemaVersion", "destinations") {
		return invalid()
	}
	var r ir.NetworkRequirements
	if json.Unmarshal(raw, &r) != nil || r.SchemaVersion != constants.CallAPINetworkSchemaVersion || len(r.Destinations) == 0 || len(r.Destinations) > constants.RuntimeIRMaxNodes {
		return invalid()
	}
	var obj ir.Object
	_ = json.Unmarshal(raw, &obj)
	var destinations []json.RawMessage
	_ = json.Unmarshal(obj["destinations"], &destinations)
	for i, d := range r.Destinations {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var fields ir.Object
		_ = json.Unmarshal(destinations[i], &fields)
		if !exact(destinations[i], "origin", "uploadsArtifacts") || !ValidOrigin(d.Origin) || string(fields["uploadsArtifacts"]) != "true" && string(fields["uploadsArtifacts"]) != "false" || i > 0 && r.Destinations[i-1].Origin >= d.Origin {
			return invalid()
		}
	}
	return &r, nil
}

// Derive consumes request-local configs returned by validation, never partial raw nodes.
func Derive(ctx context.Context, configs map[int]*Config) (*ir.NetworkRequirements, error) {
	origins := map[string]bool{}
	for _, config := range configs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if config == nil {
			return nil, fmt.Errorf("invalid Call API configuration")
		}
		upload := false
		for _, field := range config.Body.Fields {
			if config.Body.Type == "MULTIPART" && field.Type == "ARTIFACT" {
				upload = true
			}
		}
		origins[config.Origin] = origins[config.Origin] || upload
	}

	if len(origins) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(origins))
	for origin := range origins {
		keys = append(keys, origin)
	}
	slices.Sort(keys)
	r := &ir.NetworkRequirements{SchemaVersion: constants.CallAPINetworkSchemaVersion, Destinations: make([]ir.NetworkDestination, 0, len(keys))}
	for _, key := range keys {
		r.Destinations = append(r.Destinations, ir.NetworkDestination{Origin: key, UploadsArtifacts: origins[key]})
	}
	return r, nil
}
func EqualRequirements(a, b *ir.NetworkRequirements) bool { return reflect.DeepEqual(a, b) }
func CloneRequirements(r *ir.NetworkRequirements) *ir.NetworkRequirements {
	if r == nil {
		return nil
	}
	return &ir.NetworkRequirements{SchemaVersion: r.SchemaVersion, Destinations: slices.Clone(r.Destinations)}
}
