package firewall

import (
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

type LoopEvent struct {
	Text    string
	Vector  map[string]int
	SimHash uint64
	At      time.Time
}

type LoopDetector struct {
	mu              sync.Mutex
	history         map[string]*loopState
	window          time.Duration
	threshold       int
	tripDuration    time.Duration
	historySize     int
	similarityFloor float64
}

type loopState struct {
	events       []LoopEvent
	trippedUntil time.Time
}

func NewLoopDetector(window time.Duration, threshold int, tripDuration time.Duration, historySize int, floor float64) *LoopDetector {
	if threshold < 1 {
		threshold = 1
	}
	if historySize < 1 {
		historySize = 1
	}
	return &LoopDetector{
		history:         make(map[string]*loopState),
		window:          window,
		threshold:       threshold,
		tripDuration:    tripDuration,
		historySize:     historySize,
		similarityFloor: floor,
	}
}

func (d *LoopDetector) Check(sessionID, message string) (bool, float64) {
	now := time.Now()
	normalized := normalizePrompt(message)
	if normalized == "" {
		return false, 0
	}
	event := LoopEvent{
		Text:    normalized,
		Vector:  trigramVector(normalized),
		SimHash: simHash(normalized),
		At:      now,
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	state, ok := d.history[sessionID]
	if !ok {
		state = &loopState{}
		d.history[sessionID] = state
	}
	if now.Before(state.trippedUntil) {
		return true, 1
	}

	state.events = append(state.events, event)
	cutoff := now.Add(-d.window)
	filtered := state.events[:0]
	for _, existing := range state.events {
		if existing.At.After(cutoff) {
			filtered = append(filtered, existing)
		}
	}
	state.events = filtered
	if len(state.events) > d.historySize {
		state.events = append([]LoopEvent(nil), state.events[len(state.events)-d.historySize:]...)
	}

	var maxSimilarity float64
	matches := 0
	for _, existing := range state.events[:len(state.events)-1] {
		similarity := cosine(existing.Vector, event.Vector)
		hashSimilarity := 1 - float64(hamming(existing.SimHash, event.SimHash))/64
		if similarity < hashSimilarity {
			similarity = hashSimilarity
		}
		if similarity > maxSimilarity {
			maxSimilarity = similarity
		}
	}

	for _, existing := range state.events {
		similarity := cosine(existing.Vector, event.Vector)
		hashSimilarity := 1 - float64(hamming(existing.SimHash, event.SimHash))/64
		if hashSimilarity > similarity {
			similarity = hashSimilarity
		}
		if similarity >= d.similarityFloor {
			matches++
		}
	}
	if matches >= d.threshold {
		state.trippedUntil = now.Add(d.tripDuration)
		return true, maxSimilarity
	}
	return false, maxSimilarity
}

func normalizePrompt(s string) string {
	s = strings.ToLower(s)
	s = strings.Join(strings.Fields(s), " ")
	return strings.TrimSpace(s)
}

func trigramVector(s string) map[string]int {
	runes := []rune(s)
	vector := make(map[string]int)
	if len(runes) < 3 {
		vector[s]++
		return vector
	}
	for i := 0; i <= len(runes)-3; i++ {
		vector[string(runes[i:i+3])]++
	}
	return vector
}

func cosine(a, b map[string]int) float64 {
	var dot, normA, normB float64
	for key, value := range a {
		normA += float64(value * value)
		dot += float64(value * b[key])
	}
	for _, value := range b {
		normB += float64(value * value)
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

func simHash(text string) uint64 {
	vector := trigramVector(text)
	keys := make([]string, 0, len(vector))
	for key := range vector {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var bits [64]int
	for _, key := range keys {
		h := fnv.New64a()
		_, _ = h.Write([]byte(key))
		hash := h.Sum64()
		for i := 0; i < 64; i++ {
			if hash&(uint64(1)<<i) != 0 {
				bits[i] += vector[key]
			} else {
				bits[i] -= vector[key]
			}
		}
	}
	var result uint64
	for i := 0; i < 64; i++ {
		if bits[i] > 0 {
			result |= uint64(1) << i
		}
	}
	return result
}

func hamming(a, b uint64) int {
	diff := a ^ b
	count := 0
	for diff != 0 {
		count++
		diff &= diff - 1
	}
	return count
}
