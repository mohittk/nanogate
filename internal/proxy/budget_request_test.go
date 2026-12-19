package proxy

import (
	"encoding/json"
	"testing"
)

func TestApplyOutputTokenLimitUsesCompatibleField(t *testing.T) {
	tests := []struct {
		model string
		field string
	}{
		{model: "gpt-4o-mini", field: "max_tokens"},
		{model: "o1", field: "max_completion_tokens"},
	}
	for _, test := range tests {
		body, err := applyOutputTokenLimit([]byte(`{"model":"`+test.model+`"}`), 128, test.model)
		if err != nil {
			t.Fatal(err)
		}
		var request map[string]any
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatal(err)
		}
		if request[test.field] != float64(128) {
			t.Fatalf("%s limit = %#v, want 128", test.field, request[test.field])
		}
	}
}

func TestApplyOutputTokenLimitNeverRaisesClientLimit(t *testing.T) {
	body, err := applyOutputTokenLimit([]byte(`{"model":"gpt-4o-mini","max_tokens":20}`), 128, "gpt-4o-mini")
	if err != nil {
		t.Fatal(err)
	}
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	if request["max_tokens"] != float64(20) {
		t.Fatalf("client max_tokens raised: %#v", request["max_tokens"])
	}
}
