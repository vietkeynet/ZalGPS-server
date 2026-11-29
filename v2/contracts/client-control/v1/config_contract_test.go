// Reference fixture checks for CTRL-01. Not an API or runtime authorization.
package contractv1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
)

const maxRevision int64 = 9007199254740991

var ranges = map[string][2]int64{
	"interval":            {15, 3600},
	"distance":            {10, 1000},
	"heartbeat":           {60, 3600},
	"sync_batch_size":     {1, 100},
	"sync_batch_interval": {30, 3600},
	"heartbeat_max_age":   {30, 900},
}

// UseNumber preserves integer representation; bool, 1.0 and 1e0 are rejected.
func decodeExact(raw json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	err := decoder.Decode(&value)
	return value, err
}

func exactInt(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(string(number), 10, 64)
	return n, err == nil
}

func validateReference(value any, current int64) bool {
	obj, ok := value.(map[string]any)
	if !ok || len(obj) != 3 || current < 0 || current > maxRevision {
		return false
	}
	schema, ok := exactInt(obj["schema"])
	if !ok || schema != 1 {
		return false
	}
	revision, ok := exactInt(obj["revision"])
	if !ok || revision <= current || revision > maxRevision {
		return false
	}
	settings, ok := obj["settings"].(map[string]any)
	if !ok || len(settings) == 0 {
		return false
	}
	for key, value := range settings {
		if bounds, ok := ranges[key]; ok {
			n, valid := exactInt(value)
			if !valid || n < bounds[0] || n > bounds[1] {
				return false
			}
			continue
		}
		switch key {
		case "accuracy":
			s, ok := value.(string)
			if !ok || (s != "high" && s != "medium" && s != "low") {
				return false
			}
		case "sync_mode":
			s, ok := value.(string)
			if !ok || (s != "instant" && s != "batch" && s != "offline") {
				return false
			}
		case "adaptive_tracking":
			if _, ok := value.(bool); !ok {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func TestConfigSharedFixtures(t *testing.T) {
	raw, err := os.ReadFile("config-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name            string
		CurrentRevision int64
		Payload         json.RawMessage
		Accepted        bool
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("missing shared fixtures")
	}
	for _, item := range cases {
		t.Run(item.Name, func(t *testing.T) {
			value, err := decodeExact(item.Payload)
			if err != nil {
				t.Fatal(err)
			}
			if got := validateReference(value, item.CurrentRevision); got != item.Accepted {
				t.Fatalf("got %t, want %t", got, item.Accepted)
			}
		})
	}
}

func TestExactIntegerAndRevisionEdges(t *testing.T) {
	for _, value := range []string{"true", "30.0", "3e1", "-1", "3601", "9223372036854775808"} {
		t.Run(value, func(t *testing.T) {
			raw := fmt.Sprintf(`{"schema":1,"revision":1,"settings":{"interval":%s}}`, value)
			payload, err := decodeExact(json.RawMessage(raw))
			if err != nil {
				t.Fatal(err)
			}
			if validateReference(payload, 0) {
				t.Fatal("invalid integer accepted")
			}
		})
	}
	for _, value := range []string{"1.0", "1e0", "9007199254740992", "0"} {
		t.Run("revision/"+value, func(t *testing.T) {
			raw := fmt.Sprintf(`{"schema":1,"revision":%s,"settings":{"interval":30}}`, value)
			payload, err := decodeExact(json.RawMessage(raw))
			if err != nil {
				t.Fatal(err)
			}
			if validateReference(payload, 0) {
				t.Fatal("invalid revision accepted")
			}
		})
	}
}
