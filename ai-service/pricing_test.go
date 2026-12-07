package main

import (
	"encoding/json"
	"testing"
)

func TestCostUsesExactModelAndAllCalls(t *testing.T) {
	const rates = `{"model-a":{"currency":"USD","input":"2","output":"5","cached_input":"1"},"model-b":{"currency":"USD","input":3,"output":7}}`
	calls := []providerResponse{
		{Model: "model-a", Usage: json.RawMessage(`{"prompt_tokens":500,"completion_tokens":100,"prompt_tokens_details":{"cached_tokens":200}}`)},
		{Model: "model-b", Usage: json.RawMessage(`{"prompt_tokens":100,"completion_tokens":100}`)},
	}
	if cost := estimateCost(calls, rates); cost == nil || *cost != (costEstimate{Currency: "USD", Amount: "0.0023"}) {
		t.Fatal(cost)
	}
	calls[1].Model = "unpriced"
	if cost := estimateCost(calls, rates); cost != nil {
		t.Fatal(cost)
	}
}

func TestCostUnavailableForIncompleteOrInvalidUsage(t *testing.T) {
	const rates = `{"model-a":{"currency":"USD","input":2,"output":5}}`
	for _, usage := range []string{
		`{"prompt_tokens":100,"completion_tokens":100,"prompt_tokens_details":{"cached_tokens":25}}`,
		`{"prompt_tokens":100,"completion_tokens":-1}`,
		`{"prompt_tokens":100}`,
	} {
		if cost := estimateCost([]providerResponse{{Model: "model-a", Usage: json.RawMessage(usage)}}, rates); cost != nil {
			t.Fatal(cost)
		}
	}
}
