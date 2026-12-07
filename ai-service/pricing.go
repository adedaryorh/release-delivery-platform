package main

import (
	"encoding/json"
	"math/big"
	"regexp"
)

type costEstimate struct {
	Currency string `json:"currency"`
	Amount   string `json:"amount"`
}

type modelRate struct {
	Currency string      `json:"currency"`
	Input    json.Number `json:"input"`
	Output   json.Number `json:"output"`
	Cached   json.Number `json:"cached_input"`
}

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

func estimateCost(calls []providerResponse, rawRates string) *costEstimate {
	var rates map[string]json.RawMessage
	if len(calls) == 0 || json.Unmarshal([]byte(rawRates), &rates) != nil {
		return nil
	}
	total := new(big.Rat)
	currency := ""
	for _, call := range calls {
		var rate modelRate
		if json.Unmarshal(rates[call.Model], &rate) != nil || !currencyCode.MatchString(rate.Currency) || currency != "" && currency != rate.Currency {
			return nil
		}
		currency = rate.Currency
		var usage struct {
			Prompt     *int64 `json:"prompt_tokens"`
			Completion *int64 `json:"completion_tokens"`
			Details    struct {
				Cached json.RawMessage `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		}
		if json.Unmarshal(call.Usage, &usage) != nil || usage.Prompt == nil || usage.Completion == nil {
			return nil
		}
		prompt, completion := *usage.Prompt, *usage.Completion
		var cached int64
		if raw := usage.Details.Cached; len(raw) != 0 && (string(raw) == "null" || json.Unmarshal(raw, &cached) != nil) {
			return nil
		}
		if prompt < 0 || completion < 0 || cached < 0 || cached > prompt {
			return nil
		}
		rates := []json.Number{rate.Input, rate.Output}
		counts := []int64{prompt - cached, completion}
		if cached > 0 {
			rates = append(rates, rate.Cached)
			counts = append(counts, cached)
		}
		for i, value := range rates {
			price, ok := new(big.Rat).SetString(string(value))
			if !ok || price.Sign() < 0 {
				return nil
			}
			total.Add(total, price.Mul(price, big.NewRat(counts[i], 1)))
		}
	}
	total.Quo(total, big.NewRat(1_000_000, 1))
	precision, exact := total.FloatPrec()
	if !exact {
		return nil
	}
	return &costEstimate{Currency: currency, Amount: total.FloatString(precision)}
}
