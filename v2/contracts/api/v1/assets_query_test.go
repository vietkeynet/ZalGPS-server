// SPDX-License-Identifier: Apache-2.0
package v1

import (
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// This test-only model documents the draft UI contract. It must never be
// exposed as an HTTP handler or reused as an authentication implementation.
// The tenant argument is a trusted synthetic test scope, not a query input.
const mockDefaultLimit = 50
const mockMaxLimit = 100

var errMockQuery = errors.New("invalid asset query")

type mockAssetQuery struct {
	Status, Cursor string
	Limit          int
}

func parseMockAssetQuery(raw string) (mockAssetQuery, error) {
	var q mockAssetQuery
	if len(raw) > 2048 {
		return q, errMockQuery
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return q, errMockQuery
	}
	q.Limit = mockDefaultLimit
	for k, vs := range values {
		if len(vs) != 1 || vs[0] == "" {
			return mockAssetQuery{}, errMockQuery
		}
		v := vs[0]
		switch k {
		case "status":
			if len(v) > 64 || !utf8.ValidString(v) || strings.TrimSpace(v) != v || strings.ContainsAny(v, "\x00\r\n\t") {
				return mockAssetQuery{}, errMockQuery
			}
			q.Status = v
		case "limit":
			n, e := strconv.Atoi(v)
			if e != nil || strconv.Itoa(n) != v || n < 1 || n > mockMaxLimit {
				return mockAssetQuery{}, errMockQuery
			}
			q.Limit = n
		case "cursor":
			if len(v) > 512 {
				return mockAssetQuery{}, errMockQuery
			}
			for _, c := range v {
				if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
					return mockAssetQuery{}, errMockQuery
				}
			}
			q.Cursor = v
		default:
			return mockAssetQuery{}, errMockQuery
		}
	}
	return q, nil
}

type mockAsset struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}
type mockAssetPage struct {
	Items      []mockAsset `json:"items"`
	NextCursor *string     `json:"nextCursor"`
}
type mockScopedAsset struct {
	Tenant string
	Asset  mockAsset
}
type mockCursorBinding struct {
	Tenant, Status string
	Limit, Offset  int
}

// Cursors are synthetic lookup keys only. A production cursor must be
// independently integrity protected and bound to the authenticated scope.
func mockListAssets(tenant string, q mockAssetQuery, rows []mockScopedAsset, cursors map[string]mockCursorBinding) (mockAssetPage, error) {
	var page mockAssetPage
	if tenant == "" || q.Limit < 1 || q.Limit > mockMaxLimit {
		return page, errMockQuery
	}
	offset := 0
	if q.Cursor != "" {
		binding, ok := cursors[q.Cursor]
		if !ok || binding.Tenant != tenant || binding.Status != q.Status || binding.Limit != q.Limit || binding.Offset < 1 {
			return page, errMockQuery
		}
		offset = binding.Offset
	}
	matched := make([]mockAsset, 0)
	for _, row := range rows {
		if row.Tenant == tenant && (q.Status == "" || row.Asset.Status == q.Status) {
			matched = append(matched, row.Asset)
		}
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].ID < matched[j].ID })
	if offset > len(matched) || (q.Cursor != "" && offset == len(matched)) {
		return page, errMockQuery
	}
	end := offset + q.Limit
	if end > len(matched) {
		end = len(matched)
	}
	page.Items = append(make([]mockAsset, 0, end-offset), matched[offset:end]...)
	if end < len(matched) {
		// Fixtures explicitly bind deterministic opaque handles; no cursor signing.
		for key, binding := range cursors {
			if binding == (mockCursorBinding{tenant, q.Status, q.Limit, end}) {
				if page.NextCursor != nil {
					return mockAssetPage{}, errMockQuery
				}
				v := key
				page.NextCursor = &v
			}
		}
		if page.NextCursor == nil {
			return mockAssetPage{}, errMockQuery
		}
	}
	return page, nil
}

func TestAssetMockQueryBounds(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want mockAssetQuery
	}{
		{"", mockAssetQuery{Limit: 50}}, {"limit=1", mockAssetQuery{Limit: 1}}, {"status=active&limit=100&cursor=opaque_2", mockAssetQuery{Status: "active", Cursor: "opaque_2", Limit: 100}},
	} {
		got, err := parseMockAssetQuery(tc.raw)
		if err != nil || got != tc.want {
			t.Fatalf("valid query rejected: %q %v", tc.raw, err)
		}
	}
	for _, raw := range []string{"limit=0", "limit=101", "limit=-1", "limit=01", "limit=%2B1", "limit=1.0", "limit=1&limit=2", "status=", "status=active&status=inactive", "cursor=", "cursor=a%2Fb", "cursor=%00", "tenantId=tenant-b", "unknown=x", "status=%FF", "status=%0Aactive", "status=" + strings.Repeat("a", 65), "cursor=" + strings.Repeat("a", 513), "status=" + strings.Repeat("a", 2048), "cursor=%zz"} {
		if _, err := parseMockAssetQuery(raw); !errors.Is(err, errMockQuery) {
			t.Fatalf("invalid query accepted: %q", raw)
		}
	}
}

func TestAssetMockScopeAndPagination(t *testing.T) {
	rows := []mockScopedAsset{{"tenant-a", mockAsset{"asset-002", "inactive"}}, {"tenant-b", mockAsset{"asset-001", "inactive"}}, {"tenant-a", mockAsset{"asset-001", "active"}}, {"tenant-b", mockAsset{"asset-003", "active"}}}
	cursors := map[string]mockCursorBinding{"cursor-page-2": {"tenant-a", "", 1, 1}}
	for _, tc := range []struct{ tenant, raw, want string }{
		{"tenant-a", "limit=1", `{"items":[{"id":"asset-001","status":"active"}],"nextCursor":"cursor-page-2"}`},
		{"tenant-a", "limit=1&cursor=cursor-page-2", `{"items":[{"id":"asset-002","status":"inactive"}],"nextCursor":null}`},
		{"tenant-a", "status=active", `{"items":[{"id":"asset-001","status":"active"}],"nextCursor":null}`},
		{"tenant-b", "status=active", `{"items":[{"id":"asset-003","status":"active"}],"nextCursor":null}`},
		{"tenant-empty", "", `{"items":[],"nextCursor":null}`},
	} {
		q, err := parseMockAssetQuery(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		p, err := mockListAssets(tc.tenant, q, rows, cursors)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(p)
		if err != nil || !jsonEqual(b, json.RawMessage(tc.want)) || validatePage(b) != nil {
			t.Fatalf("unexpected mock page: %s %v", b, err)
		}
	}
	for _, tc := range []struct{ tenant, raw string }{{"tenant-b", "limit=1&cursor=cursor-page-2"}, {"tenant-a", "limit=2&cursor=cursor-page-2"}, {"tenant-a", "status=active&limit=1&cursor=cursor-page-2"}, {"tenant-a", "limit=1&cursor=unknown"}, {"", ""}} {
		q, err := parseMockAssetQuery(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		p, err := mockListAssets(tc.tenant, q, rows, cursors)
		if !errors.Is(err, errMockQuery) || p.Items != nil || p.NextCursor != nil {
			t.Fatal("invalid scope returned data")
		}
	}
}
