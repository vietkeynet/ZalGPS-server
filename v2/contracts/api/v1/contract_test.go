package v1

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestContractAndFixtures(t *testing.T) {
	spec, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := validateContract(string(spec)); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile("fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string]json.RawMessage
	if err := rejectDuplicateKeys(data); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	want := map[string]json.RawMessage{
		"empty":     json.RawMessage(`{"items":[],"nextCursor":null}`),
		"page":      json.RawMessage(`{"items":[{"id":"asset-001","status":"active"}],"nextCursor":"cursor-page-2"}`),
		"finalPage": json.RawMessage(`{"items":[{"id":"asset-002","status":"inactive"}],"nextCursor":null}`),
		"filtered":  json.RawMessage(`{"items":[{"id":"asset-001","status":"active"}],"nextCursor":null}`),
	}
	if len(fixtures) != len(want) {
		t.Fatalf("fixture names = %v, want exactly %v", keys(fixtures), keys(want))
	}
	for name, expected := range want {
		t.Run(name, func(t *testing.T) {
			actual, ok := fixtures[name]
			if !ok || !jsonEqual(actual, expected) {
				t.Fatalf("fixture = %s, want %s", actual, expected)
			}
			if err := validatePage(actual); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, malformed := range []string{
		`{"items":[]}`, `{"items":[],"nextCursor":null,"extra":true}`,
		`{"items":[{"id":"asset","status":"active","extra":1}],"nextCursor":null}`,
		`{"items":[{"id":"","status":"active"}],"nextCursor":null}`,
		`{"items":[{"id":"asset","status":""}],"nextCursor":null}`,
		`{"items":null,"nextCursor":null}`, `{"items":[],"nextCursor":4}`,
		`{"items":[{"id":"asset","id":"shadow","status":"active"}],"nextCursor":null}`,
		`{"items":[],"items":[],"nextCursor":null}`,
	} {
		if err := validatePage(json.RawMessage(malformed)); err == nil {
			t.Errorf("accepted malformed page %s", malformed)
		}
	}
}

func validateContract(spec string) error {
	lines := strings.Split(spec, "\n")
	contains := func(want string) bool {
		for _, line := range lines {
			if strings.TrimSpace(line) == want {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		"openapi: 3.1.0", "/v2/assets:", "get:", "operationId: listAssets",
		"'200':", "application/json:", "AssetPage:", "Asset:",
	} {
		if !contains(want) {
			return &contractError{want}
		}
	}
	for _, name := range []string{"status", "limit", "cursor"} {
		if !strings.Contains(spec, "- name: "+name+"\n          in: query\n          required: false\n          schema:") {
			return &contractError{"optional query parameter " + name}
		}
	}
	for _, want := range []string{
		"$ref: '#/components/schemas/AssetPage'",
		"$ref: '#/components/schemas/Asset'",
		"required: [items, nextCursor]", "required: [id, status]",
		"type: [string, 'null']",
		"Asset:\n      type: object\n      additionalProperties: false\n      required: [id, status]",
		"id:\n          type: string\n          minLength: 1",
		"status:\n          type: string\n          minLength: 1",
		"AssetPage:\n      type: object\n      additionalProperties: false\n      required: [items, nextCursor]",
	} {
		if !strings.Contains(spec, want) {
			return &contractError{want}
		}
	}
	return nil
}

type contractError struct{ want string }

func (e *contractError) Error() string { return "OpenAPI contract missing " + e.want }

func validatePage(raw json.RawMessage) error {
	if err := rejectDuplicateKeys(raw); err != nil {
		return errInvalidPage
	}
	var page map[string]json.RawMessage
	if err := json.Unmarshal(raw, &page); err != nil {
		return err
	}
	if len(page) != 2 || page["items"] == nil || page["nextCursor"] == nil {
		return errInvalidPage
	}
	var items []json.RawMessage
	if err := json.Unmarshal(page["items"], &items); err != nil || items == nil {
		return errInvalidPage
	}
	for _, rawItem := range items {
		var item map[string]json.RawMessage
		if err := json.Unmarshal(rawItem, &item); err != nil || len(item) != 2 || item["id"] == nil || item["status"] == nil {
			return errInvalidPage
		}
		for _, field := range []string{"id", "status"} {
			var value string
			if err := json.Unmarshal(item[field], &value); err != nil || value == "" {
				return errInvalidPage
			}
		}
	}
	var cursor *string
	if err := json.Unmarshal(page["nextCursor"], &cursor); err != nil {
		return errInvalidPage
	}
	return nil
}

var errInvalidPage = errors.New("invalid asset page")

func rejectDuplicateKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := consumeJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errInvalidPage
	}
	return nil
}

func consumeJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return errInvalidPage
			}
			seen[name] = true
			if err := consumeJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := consumeJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return errInvalidPage
	}
}

func jsonEqual(a, b json.RawMessage) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && bytes.Equal(mustJSON(left), mustJSON(right))
}

func mustJSON(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}

func keys[V any](values map[string]V) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	return result
}
