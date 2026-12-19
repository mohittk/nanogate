package firewall

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestBudgetTrackerReservesSessionBudgetAtomically(t *testing.T) {
	tracker := NewBudgetTracker()
	reservation, available, ok := tracker.ReserveRemaining("task-1", 1)
	if !ok || available != 1 {
		t.Fatalf("first reservation = %v, %v", available, ok)
	}
	if _, _, ok := tracker.ReserveRemaining("task-1", 1); ok {
		t.Fatal("parallel request reserved already-reserved task budget")
	}
	if !tracker.SetActual(reservation, 0.25) {
		t.Fatal("expected actual spend within reservation")
	}
	if spend := tracker.Finish(reservation, 0.25); spend != 0.25 {
		t.Fatalf("finished spend = %v, want 0.25", spend)
	}
	_, available, ok = tracker.ReserveRemaining("task-1", 1)
	if !ok || available < 0.749999 || available > 0.750001 {
		t.Fatalf("remaining budget = %v, want 0.75", available)
	}
}

func TestBudgetTrackerConcurrentReservationsCannotExceedCap(t *testing.T) {
	tracker := NewBudgetTracker()
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if reservation, _, ok := tracker.ReserveRemaining("shared", 1); ok {
				accepted.Add(1)
				tracker.Finish(reservation, 1)
			}
		}()
	}
	wg.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("accepted reservations = %d, want 1", accepted.Load())
	}
}

func TestEstimateCost(t *testing.T) {
	cost, known := EstimateCost("gpt-4o-mini", 1000, 1000)
	if !known {
		t.Fatal("expected gpt-4o-mini pricing to be known")
	}
	if cost < 0.000749 || cost > 0.000751 {
		t.Fatalf("cost = %f, want 0.000750", cost)
	}
}

func TestPricingUsesSpecificKnownModelAndMarksUnknown(t *testing.T) {
	price, known := LookupPricing("gpt-4o-mini")
	if !known || price.InputPerMillionUSD != 0.15 || price.OutputPerMillionUSD != 0.60 {
		t.Fatalf("gpt-4o-mini pricing = %+v, known=%v", price, known)
	}
	if _, known := LookupPricing("some-unlisted-model"); known {
		t.Fatal("unknown model was assigned an invented price")
	}
	if cost, known := EstimateCost("qwen2.5:0.5b", 100, 100); !known || cost != 0 {
		t.Fatalf("local Qwen API spend = %f, known=%v; want known zero provider cost", cost, known)
	}
}

func TestINRPricingConvertsToUSDForSpendAndBudgets(t *testing.T) {
	const inrPerUSD = 100.0
	price, known := LookupPricingWithOverridesAndFX("gemma-4-E4B-it", nil, inrPerUSD)
	if !known || price.InputPerMillionUSD != 0.03 || price.OutputPerMillionUSD != 0.08 {
		t.Fatalf("converted pricing = %+v, known=%v; want $0.03/$0.08", price, known)
	}

	cost, known := EstimateCostWithOverridesAndFX("gemma-4-E4B-it", 1_000_000, 1_000_000, nil, inrPerUSD)
	if !known || cost < 0.109999 || cost > 0.110001 {
		t.Fatalf("converted cost = %f, known=%v; want $0.11", cost, known)
	}
}

func TestINRPricingRequiresValidExchangeRate(t *testing.T) {
	pricing := map[string]ModelPricing{
		"custom-model": {
			Currency:         "INR",
			InputPerMillion:  2,
			OutputPerMillion: 4,
		},
	}
	if _, known := LookupPricingWithOverridesAndFX("custom-model", pricing, 0); known {
		t.Fatal("INR pricing without an exchange rate should be unknown")
	}
	pricing["invalid-model"] = ModelPricing{Currency: "EUR", InputPerMillion: 1, OutputPerMillion: 2}
	if _, known := LookupPricingWithOverridesAndFX("invalid-model", pricing, 100); known {
		t.Fatal("unsupported pricing currency should be unknown")
	}
	pricing["conflicting-model"] = ModelPricing{
		Currency:            "INR",
		InputPerMillionUSD:  1,
		OutputPerMillionUSD: 2,
	}
	if _, known := LookupPricingWithOverridesAndFX("conflicting-model", pricing, 100); known {
		t.Fatal("conflicting currency fields should be unknown")
	}
}
