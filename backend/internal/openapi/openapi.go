// Package openapi serves the OpenAPI 3.1 description of the HTTP API.
//
// The document is hand-written in openapi.json. At start-up the DataRow schema
// is completed from the column registry, so the 34 data columns are described
// from the same source the API uses and cannot drift.
package openapi

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"

	"dislocator/backend/internal/columns"
)

//go:embed openapi.json
var raw []byte

var doc []byte

func init() {
	var err error
	doc, err = build()
	if err != nil {
		panic(fmt.Sprintf("openapi: %v", err))
	}
}

// build parses the embedded document and adds one DataRow property per column.
func build() ([]byte, error) {
	var spec map[string]interface{}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("cannot parse embedded openapi.json: %w", err)
	}
	props, err := dataRowProperties(spec)
	if err != nil {
		return nil, err
	}
	for _, c := range columns.All() {
		props[c.Key] = columnSchema(c)
	}
	return json.Marshal(spec)
}

func dataRowProperties(spec map[string]interface{}) (map[string]interface{}, error) {
	path := []string{"components", "schemas", "DataRow", "properties"}
	cur := spec
	for _, k := range path {
		next, ok := cur[k].(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("openapi.json has no object at %v", path)
		}
		cur = next
	}
	return cur, nil
}

// columnSchema describes a column value as the API returns it (see
// handlers.formatValue): every value may be null, dates and datetimes are
// strings without a time zone.
func columnSchema(c columns.Column) map[string]interface{} {
	s := map[string]interface{}{"description": c.Label}
	if c.Group != nil {
		s["description"] = *c.Group + " / " + c.Label
	}
	switch c.Type {
	case columns.TypeInteger:
		s["type"] = []string{"integer", "null"}
		s["format"] = "int64"
	case columns.TypeDate, columns.TypeDateTime:
		s["type"] = []string{"string", "null"}
		s["pattern"] = `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}$`
		s["examples"] = []string{"2026-09-01T06:23:00"}
	default:
		s["type"] = []string{"string", "null"}
	}
	return s
}

// JSON returns the complete OpenAPI document.
func JSON() []byte { return doc }

// Handler serves the OpenAPI document. It needs no authentication.
func Handler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc)
}
