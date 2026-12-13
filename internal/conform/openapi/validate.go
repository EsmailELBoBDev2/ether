// Package openapi validates JSON responses against OpenAPI 3 and Swagger 2 documents.
package openapi

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Document struct{ root map[string]any }

func Parse(data []byte) (*Document, error) {
	var root map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&root); err != nil {
		return nil, err
	}
	version, _ := root["openapi"].(string)
	swagger, _ := root["swagger"].(string)
	if !strings.HasPrefix(version, "3.") && swagger != "2.0" {
		return nil, fmt.Errorf("unsupported OpenAPI version")
	}
	return &Document{root}, nil
}
func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func (d *Document) resolve(v any) (map[string]any, error) {
	m := obj(v)
	if m == nil {
		return nil, fmt.Errorf("expected schema object")
	}
	if r, ok := m["$ref"].(string); ok {
		if !strings.HasPrefix(r, "#/") {
			return nil, fmt.Errorf("external reference not supported: %s", r)
		}
		var v any = d.root
		for _, part := range strings.Split(r[2:], "/") {
			part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
			v = obj(v)[part]
			if v == nil {
				return nil, fmt.Errorf("missing reference %s", r)
			}
		}
		return obj(v), nil
	}
	return m, nil
}

var pathVariable = regexp.MustCompile(`\{[^{}]+\}`)

// segmentMatch ranks literal segments above mixed segments and bare variables.
func segmentMatch(pattern, segment string) (int, bool) {
	variables := pathVariable.FindAllStringIndex(pattern, -1)
	if len(variables) == 0 {
		return 2, pattern == segment
	}
	var expression strings.Builder
	expression.WriteByte('^')
	start, literalBytes := 0, 0
	for _, variable := range variables {
		expression.WriteString(regexp.QuoteMeta(pattern[start:variable[0]]))
		literalBytes += variable[0] - start
		expression.WriteString(".+")
		start = variable[1]
	}
	expression.WriteString(regexp.QuoteMeta(pattern[start:]))
	expression.WriteByte('$')
	if !regexp.MustCompile("(?s)" + expression.String()).MatchString(segment) {
		return 0, false
	}
	if literalBytes+len(pattern)-start > 0 {
		return 1, true
	}
	return 0, true
}

func pathSpecificity(pattern, path string) ([]int, bool) {
	a := strings.Split(strings.Trim(pattern, "/"), "/")
	b := strings.Split(strings.Trim(path, "/"), "/")
	if len(a) != len(b) {
		return nil, false
	}
	ranks := make([]int, len(a))
	for i := range a {
		rank, matches := segmentMatch(a[i], b[i])
		if !matches {
			return nil, false
		}
		ranks[i] = rank
	}
	return ranks, true
}

func mediaType(value string) string {
	name, _, _ := strings.Cut(value, ";")
	return strings.ToLower(strings.TrimSpace(name))
}

func contentEntry(content map[string]any, media string) map[string]any {
	candidates := []string{media}
	if typ, _, ok := strings.Cut(media, "/"); ok {
		candidates = append(candidates, typ+"/*")
	}
	candidates = append(candidates, "*/*")
	for _, candidate := range candidates {
		if entry := obj(content[candidate]); entry != nil {
			return entry
		}
		var entry map[string]any
		for name, value := range content {
			if mediaType(name) == candidate && obj(value) != nil {
				if entry != nil {
					return nil
				}
				entry = obj(value)
			}
		}
		if entry != nil {
			return entry
		}
	}
	return nil
}

// Validate checks status and JSON schema. HLS routes are deliberately excluded.
func (d *Document) Validate(method, requestPath string, status int, contentType string, body []byte) error {
	schema, err := d.responseSchema(method, requestPath, status, contentType, body)
	if err != nil || schema == nil {
		return err
	}
	var value any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err = dec.Decode(&value); err != nil {
		return fmt.Errorf("response JSON: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("trailing data after JSON value")
	}
	return d.validate(schema, value, "$", 0)
}

// responseSchema selects the concrete operation and response schema.
func (d *Document) responseSchema(method, requestPath string, status int, contentType string, body []byte) (any, error) {
	u, err := url.Parse(requestPath)
	if err != nil {
		return nil, err
	}
	path := u.Path
	if strings.HasSuffix(path, ".m3u8") || strings.HasSuffix(path, ".ts") || strings.HasSuffix(path, ".m4s") {
		return nil, nil
	}
	paths := obj(d.root["paths"])
	var selected map[string]any
	var best []int
	bestLiteral, bestMixed := -1, -1
	ambiguous := false
	for pattern, entry := range paths {
		ranks, matches := pathSpecificity(pattern, path)
		if !matches {
			continue
		}
		literal, mixed := 0, 0
		for _, rank := range ranks {
			switch rank {
			case 2:
				literal++
			case 1:
				mixed++
			}
		}
		comparison := cmp.Compare(literal, bestLiteral)
		if comparison == 0 {
			comparison = cmp.Compare(mixed, bestMixed)
		}
		if comparison == 0 {
			comparison = slices.Compare(ranks, best)
		}
		if comparison > 0 {
			selected, best, bestLiteral, bestMixed, ambiguous = obj(entry), ranks, literal, mixed, false
		} else if comparison == 0 {
			ambiguous = true
		}
	}
	if ambiguous {
		return nil, fmt.Errorf("ambiguous path %s", path)
	}
	operation := obj(selected[strings.ToLower(method)])
	if operation == nil {
		return nil, fmt.Errorf("no specification for %s %s", method, path)
	}
	responses := obj(operation["responses"])
	v := responses[strconv.Itoa(status)]
	if v == nil {
		v = responses[fmt.Sprintf("%dXX", status/100)]
	}
	if v == nil {
		v = responses["default"]
	}
	if v == nil {
		return nil, fmt.Errorf("status %d not documented", status)
	}
	response, err := d.resolve(v)
	if err != nil {
		return nil, err
	}
	schema := response["schema"]
	if content := obj(response["content"]); content != nil {
		media := mediaType(contentType)
		entry := contentEntry(content, media)
		if entry == nil {
			if len(body) == 0 {
				return nil, nil
			}
			return nil, fmt.Errorf("content type %q not documented", media)
		}
		schema = entry["schema"]
	}
	if schema == nil {
		if len(body) != 0 {
			return nil, fmt.Errorf("response has body but no schema")
		}
		return nil, nil
	}
	return schema, nil
}
func (d *Document) validate(schema any, v any, path string, depth int) error {
	if depth > 128 {
		return fmt.Errorf("%s: schema nesting exceeds limit", path)
	}
	s, err := d.resolve(schema)
	if err != nil {
		return err
	}
	if v == nil {
		if values, ok := s["enum"].([]any); ok {
			allowed := false
			for _, item := range values {
				if item == nil {
					allowed = true
					break
				}
			}
			if !allowed {
				return fmt.Errorf("%s: value outside enum", path)
			}
		}
		if s["nullable"] == true || s["type"] == "null" {
			return nil
		}
		if kinds, ok := s["type"].([]any); ok {
			for _, kind := range kinds {
				if kind == "null" {
					return nil
				}
			}
		}
		return fmt.Errorf("%s: null not allowed", path)
	}
	if kinds, ok := s["type"].([]any); ok {
		for _, kind := range kinds {
			name, ok := kind.(string)
			if !ok || name == "null" {
				continue
			}
			clone := make(map[string]any, len(s))
			for k, val := range s {
				clone[k] = val
			}
			clone["type"] = name
			if d.validate(clone, v, path, depth+1) == nil {
				return nil
			}
		}
		return fmt.Errorf("%s: no matching schema type", path)
	}
	for _, kind := range []string{"allOf", "anyOf", "oneOf"} {
		if variants, ok := s[kind].([]any); ok {
			matches := 0
			for _, a := range variants {
				if d.validate(a, v, path, depth+1) == nil {
					matches++
				}
			}
			if (kind == "allOf" && matches != len(variants)) || (kind == "anyOf" && matches == 0) || (kind == "oneOf" && matches != 1) {
				return fmt.Errorf("%s: %s mismatch", path, kind)
			}
		}
	}
	if enum, ok := s["enum"].([]any); ok {
		value, _ := json.Marshal(v)
		found := false
		for _, e := range enum {
			b, _ := json.Marshal(e)
			if bytes.Equal(value, b) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s: value outside enum", path)
		}
	}
	typ, _ := s["type"].(string)
	switch typ {
	case "", "object":
		m, ok := v.(map[string]any)
		if !ok {
			if typ == "object" {
				return fmt.Errorf("%s: expected object", path)
			}
			break
		}
		for _, r := range array(s["required"]) {
			name, _ := r.(string)
			if _, ok = m[name]; !ok {
				return fmt.Errorf("%s: missing %s", path, name)
			}
		}
		props := obj(s["properties"])
		for k, val := range m {
			if spec, ok := props[k]; ok {
				if err := d.validate(spec, val, path+"/"+k, depth+1); err != nil {
					return err
				}
			} else if s["additionalProperties"] == false {
				return fmt.Errorf("%s: unexpected %s", path, k)
			} else if add, ok := s["additionalProperties"].(map[string]any); ok {
				if err := d.validate(add, val, path+"/"+k, depth+1); err != nil {
					return err
				}
			}
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s: expected array", path)
		}
		if n, ok := number(s["minItems"]); ok && float64(len(arr)) < n {
			return fmt.Errorf("%s: too few items", path)
		}
		if n, ok := number(s["maxItems"]); ok && float64(len(arr)) > n {
			return fmt.Errorf("%s: too many items", path)
		}
		if item := s["items"]; item != nil {
			for i, val := range arr {
				if err := d.validate(item, val, fmt.Sprintf("%s/%d", path, i), depth+1); err != nil {
					return err
				}
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%s: expected string", path)
		}
		if n, ok := number(s["minLength"]); ok && float64(utf8.RuneCountInString(str)) < n {
			return fmt.Errorf("%s: string too short", path)
		}
		if n, ok := number(s["maxLength"]); ok && float64(utf8.RuneCountInString(str)) > n {
			return fmt.Errorf("%s: string too long", path)
		}
		if pattern, ok := s["pattern"].(string); ok {
			re, e := regexp.Compile(pattern)
			if e != nil {
				return fmt.Errorf("%s: unsupported pattern: %w", path, e)
			}
			if !re.MatchString(str) {
				return fmt.Errorf("%s: pattern mismatch", path)
			}
		}
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s: expected integer", path)
		}
		if _, err := strconv.ParseInt(string(n), 10, 64); err != nil {
			return fmt.Errorf("%s: expected integer", path)
		}
	case "number":
		if _, ok := v.(json.Number); !ok {
			return fmt.Errorf("%s: expected number", path)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s: expected boolean", path)
		}
	default:
		return fmt.Errorf("%s: unsupported schema type %q", path, typ)
	}
	if n, ok := number(v); ok {
		if min, ok := number(s["minimum"]); ok && (n < min || (n == min && s["exclusiveMinimum"] == true)) {
			return fmt.Errorf("%s: below minimum", path)
		}
		if max, ok := number(s["maximum"]); ok && (n > max || (n == max && s["exclusiveMaximum"] == true)) {
			return fmt.Errorf("%s: above maximum", path)
		}
	}
	return nil
}
func number(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}
func array(v any) []any { a, _ := v.([]any); return a }
