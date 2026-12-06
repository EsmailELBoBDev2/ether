package plugins

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSettingKindsTextareaColorRows(t *testing.T) {
	schema := json.RawMessage(`{"groups":[{"id":"looks","title":"Looks","fields":[
		{"key":"css","kind":"textarea","label":"CSS","code":true,"lines":8},
		{"key":"accent","kind":"color","label":"Colour"},
		{"key":"birthdays","kind":"rows","label":"Birthdays","columns":[
			{"key":"name","kind":"text","label":"Name"},
			{"key":"viewer","kind":"viewer","label":"Who sees it"},
			{"key":"look","kind":"textarea","label":"CSS"}
		]}
	]}]}`)
	if err := LintSettingsSchema(schema); err != nil {
		t.Fatalf("lint: %v", err)
	}
	for name, bad := range map[string]string{
		"no columns":    `{"groups":[{"id":"g","title":"G","fields":[{"key":"r","kind":"rows","label":"R"}]}]}`,
		"nested rows":   `{"groups":[{"id":"g","title":"G","fields":[{"key":"r","kind":"rows","label":"R","columns":[{"key":"x","kind":"rows","label":"X","columns":[{"key":"y","kind":"text","label":"Y"}]}]}]}]}`,
		"secret column": `{"groups":[{"id":"g","title":"G","fields":[{"key":"r","kind":"rows","label":"R","columns":[{"key":"x","kind":"secret","label":"X"}]}]}]}`,
	} {
		if err := LintSettingsSchema(json.RawMessage(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	ok := map[string]any{
		"css":       ".ether-season::before{}",
		"accent":    "#e3424f",
		"birthdays": []any{map[string]any{"name": "Esmail EL BoB", "viewer": float64(1)}},
	}
	if err := validateSettingsValues(schema, ok); err != nil {
		t.Fatalf("valid values: %v", err)
	}
	if err := validateSettingsValues(schema, map[string]any{"accent": ""}); err != nil {
		t.Fatalf("empty colour: %v", err)
	}
	for name, values := range map[string]map[string]any{
		"colour word":  {"accent": "red"},
		"short hex":    {"accent": "#fff"},
		"textarea num": {"css": float64(3)},
		"huge css":     {"css": strings.Repeat("a", maxTextareaBytes+1)},
		"rows string":  {"birthdays": "x"},
		"row not obj":  {"birthdays": []any{"x"}},
	} {
		if err := validateSettingsValues(schema, values); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	many := make([]any, maxRows+1)
	for i := range many {
		many[i] = map[string]any{}
	}
	if err := validateSettingsValues(schema, map[string]any{"birthdays": many}); err == nil {
		t.Error("too many rows accepted")
	}
}
