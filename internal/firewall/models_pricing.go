package firewall

import (
	"math"
	"sort"
	"strings"
)

type ModelPricing struct {
	InputPerMillionUSD  float64 `yaml:"input_per_million_usd" json:"input_per_million_usd"`
	OutputPerMillionUSD float64 `yaml:"output_per_million_usd" json:"output_per_million_usd"`
	Currency            string  `yaml:"currency,omitempty" json:"currency,omitempty"`
	InputPerMillion     float64 `yaml:"input_per_million,omitempty" json:"input_per_million,omitempty"`
	OutputPerMillion    float64 `yaml:"output_per_million,omitempty" json:"output_per_million,omitempty"`
}

const DefaultINRPerUSD = 92.31 // Reference rate on 2026-12-18; config can override it.

var defaultPricing = map[string]ModelPricing{
	"gpt-4o":            {InputPerMillionUSD: 2.50, OutputPerMillionUSD: 10},
	"gpt-4o-mini":       {InputPerMillionUSD: 0.15, OutputPerMillionUSD: 0.60},
	"gpt-4.1":           {InputPerMillionUSD: 2.00, OutputPerMillionUSD: 8},
	"gpt-4.1-mini":      {InputPerMillionUSD: 0.40, OutputPerMillionUSD: 1.60},
	"o1":                {InputPerMillionUSD: 15, OutputPerMillionUSD: 60},
	"o3-mini":           {InputPerMillionUSD: 1.10, OutputPerMillionUSD: 4.40},
	"claude-3-5-sonnet": {InputPerMillionUSD: 3, OutputPerMillionUSD: 15},
	"claude-3-7-sonnet": {InputPerMillionUSD: 3, OutputPerMillionUSD: 15},
	"gemini-1.5-pro":    {InputPerMillionUSD: 1.25, OutputPerMillionUSD: 5},
	"gemini-2.0-flash":  {InputPerMillionUSD: 0.10, OutputPerMillionUSD: 0.40},
	"qwen2.5:0.5b":      {InputPerMillionUSD: 0, OutputPerMillionUSD: 0},
	"gemma-4-e4b-it":    {Currency: "INR", InputPerMillion: 3, OutputPerMillion: 8},
}

func LookupPricing(model string) (ModelPricing, bool) {
	return LookupPricingWithOverridesAndFX(model, nil, DefaultINRPerUSD)
}

func LookupPricingWithOverrides(model string, overrides map[string]ModelPricing) (ModelPricing, bool) {
	return LookupPricingWithOverridesAndFX(model, overrides, DefaultINRPerUSD)
}

func LookupPricingWithOverridesAndFX(model string, overrides map[string]ModelPricing, inrPerUSD float64) (ModelPricing, bool) {
	pricing, ok := lookupRawPricing(model, overrides)
	if !ok {
		return ModelPricing{}, false
	}
	return pricing.convertToUSD(inrPerUSD)
}

func lookupRawPricing(model string, overrides map[string]ModelPricing) (ModelPricing, bool) {
	model = strings.ToLower(model)
	prices := make(map[string]ModelPricing, len(defaultPricing)+len(overrides))
	for key, value := range defaultPricing {
		prices[key] = value
	}
	for key, value := range overrides {
		prices[strings.ToLower(key)] = value
	}
	if price, ok := prices[model]; ok {
		return price, true
	}
	names := make([]string, 0, len(prices))
	for name := range prices {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return len(names[i]) > len(names[j]) })
	for _, name := range names {
		price := prices[name]
		if strings.Contains(model, name) {
			return price, true
		}
	}
	return ModelPricing{}, false
}

func LookupNativePricing(model string) (ModelPricing, bool) {
	return lookupRawPricing(model, nil)
}

func EstimateCost(model string, inputTokens, outputTokens int) (float64, bool) {
	return EstimateCostWithOverridesAndFX(model, inputTokens, outputTokens, nil, DefaultINRPerUSD)
}

func EstimateCostWithOverrides(model string, inputTokens, outputTokens int, overrides map[string]ModelPricing) (float64, bool) {
	return EstimateCostWithOverridesAndFX(model, inputTokens, outputTokens, overrides, DefaultINRPerUSD)
}

func EstimateCostWithOverridesAndFX(model string, inputTokens, outputTokens int, overrides map[string]ModelPricing, inrPerUSD float64) (float64, bool) {
	price, ok := LookupPricingWithOverridesAndFX(model, overrides, inrPerUSD)
	if !ok {
		return 0, false
	}
	return float64(inputTokens)*price.InputPerMillionUSD/1_000_000 +
		float64(outputTokens)*price.OutputPerMillionUSD/1_000_000, true
}

func (p ModelPricing) convertToUSD(inrPerUSD float64) (ModelPricing, bool) {
	currency := strings.ToUpper(strings.TrimSpace(p.Currency))
	if currency == "" {
		currency = "USD"
	}
	if p.Currency != "" && (p.InputPerMillionUSD != 0 || p.OutputPerMillionUSD != 0) {
		return ModelPricing{}, false
	}

	input, output := p.InputPerMillionUSD, p.OutputPerMillionUSD
	if p.Currency != "" || p.InputPerMillion != 0 || p.OutputPerMillion != 0 {
		input, output = p.InputPerMillion, p.OutputPerMillion
	}
	if input < 0 || output < 0 || math.IsNaN(input) || math.IsNaN(output) ||
		math.IsInf(input, 0) || math.IsInf(output, 0) {
		return ModelPricing{}, false
	}

	switch currency {
	case "USD":
		return ModelPricing{InputPerMillionUSD: input, OutputPerMillionUSD: output}, true
	case "INR":
		if inrPerUSD <= 0 || math.IsNaN(inrPerUSD) || math.IsInf(inrPerUSD, 0) {
			return ModelPricing{}, false
		}
		return ModelPricing{
			InputPerMillionUSD:  input / inrPerUSD,
			OutputPerMillionUSD: output / inrPerUSD,
		}, true
	default:
		return ModelPricing{}, false
	}
}
