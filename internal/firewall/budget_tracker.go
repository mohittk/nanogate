package firewall

import (
	"math"
	"sync"
)

type BudgetTracker struct {
	mu           sync.Mutex
	spend        map[string]float64
	initialized  map[string]bool
	reserved     map[string]float64
	limits       map[string]float64
	reservations map[uint64]budgetReservation
	nextID       uint64
}

type BudgetReservation struct {
	id        uint64
	sessionID string
}

type budgetReservation struct {
	amount float64
	actual float64
	cap    float64
}

func NewBudgetTracker() *BudgetTracker {
	return &BudgetTracker{
		spend:        make(map[string]float64),
		initialized:  make(map[string]bool),
		reserved:     make(map[string]float64),
		limits:       make(map[string]float64),
		reservations: make(map[uint64]budgetReservation),
	}
}

func (b *BudgetTracker) SetLimit(sessionID string, cap float64) float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if current := b.limits[sessionID]; current == 0 || cap < current {
		b.limits[sessionID] = cap
	}
	return b.limits[sessionID]
}

func (b *BudgetTracker) Limit(sessionID string) float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limits[sessionID]
}

func (b *BudgetTracker) Spend(sessionID string) float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spend[sessionID]
}

func (b *BudgetTracker) RecordSpend(sessionID string, amount float64) float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initialized[sessionID] = true
	if amount > 0 {
		b.spend[sessionID] += amount
	}
	return b.spend[sessionID]
}

func (b *BudgetTracker) SeedSpend(sessionID string, amount float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.initialized[sessionID] {
		return
	}
	b.spend[sessionID] = amount
	b.initialized[sessionID] = true
}

func (b *BudgetTracker) ReserveRemaining(sessionID string, cap float64) (*BudgetReservation, float64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.initialized[sessionID] = true
	available := cap - b.spend[sessionID] - b.reserved[sessionID]
	if available <= 0 {
		return nil, 0, false
	}
	b.nextID++
	reservation := &BudgetReservation{id: b.nextID, sessionID: sessionID}
	b.reservations[reservation.id] = budgetReservation{amount: available, cap: cap}
	b.reserved[sessionID] += available
	return reservation, available, true
}

func (b *BudgetTracker) SetActual(reservation *BudgetReservation, actual float64) bool {
	if reservation == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	state, ok := b.reservations[reservation.id]
	if !ok {
		return false
	}
	projected := b.spend[reservation.sessionID] +
		b.reserved[reservation.sessionID] - state.amount + actual
	if projected > state.cap {
		return false
	}
	state.actual = actual
	b.reservations[reservation.id] = state
	return true
}

func (b *BudgetTracker) Finish(reservation *BudgetReservation, actual float64) float64 {
	if reservation == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	state, ok := b.reservations[reservation.id]
	if !ok {
		return b.spend[reservation.sessionID]
	}
	b.reserved[reservation.sessionID] -= state.amount
	if b.reserved[reservation.sessionID] <= 0 {
		delete(b.reserved, reservation.sessionID)
	}
	if actual > 0 {
		b.spend[reservation.sessionID] += actual
	}
	delete(b.reservations, reservation.id)
	return b.spend[reservation.sessionID]
}

func (b *BudgetTracker) FinishReserved(reservation *BudgetReservation) (float64, float64) {
	if reservation == nil {
		return 0, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	state, ok := b.reservations[reservation.id]
	if !ok {
		return b.spend[reservation.sessionID], 0
	}
	b.reserved[reservation.sessionID] -= state.amount
	if b.reserved[reservation.sessionID] <= 0 {
		delete(b.reserved, reservation.sessionID)
	}
	b.spend[reservation.sessionID] += state.amount
	delete(b.reservations, reservation.id)
	return b.spend[reservation.sessionID], state.amount
}

func (b *BudgetTracker) Release(reservation *BudgetReservation) {
	b.Finish(reservation, 0)
}

func (b *BudgetTracker) Remaining(sessionID string, cap float64) float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := cap - b.spend[sessionID] - b.reserved[sessionID]
	if remaining < 0 {
		return 0
	}
	return remaining
}

func EstimateInputTokens(body []byte) int {
	return int(math.Ceil(float64(len(body)) / 3))
}

func EstimateOutputTokens(text string) int {
	return int(math.Ceil(float64(len(text)) / 3))
}
