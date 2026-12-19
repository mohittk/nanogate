package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"strings"
)

type Embedder interface {
	Embed(text string) ([256]float32, error)
}

type LocalHashingEmbedder struct{}

func (LocalHashingEmbedder) Embed(text string) ([256]float32, error) {
	var vector [256]float32
	normalized := strings.ToLower(strings.Join(strings.Fields(text), " "))
	runes := []rune(normalized)
	weights := make(map[string]float64)
	if len(runes) >= 3 {
		for i := 0; i <= len(runes)-3; i++ {
			weights[string(runes[i:i+3])]++
		}
	}
	for _, unit := range strings.Fields(normalized) {
		weights["w:"+unit]++
	}
	for feature, count := range weights {
		sum := sha256.Sum256([]byte(feature))
		index := int(sum[0])<<8 | int(sum[1])
		index %= 256
		sign := float32(1)
		if sum[2]&1 != 0 {
			sign = -1
		}
		vector[index] += sign * float32(1+math.Log(count))
	}
	var norm float64
	for _, value := range vector {
		norm += float64(value * value)
	}
	if norm > 0 {
		inverse := float32(1 / math.Sqrt(norm))
		for i := range vector {
			vector[i] *= inverse
		}
	}
	return vector, nil
}

func Cosine(a, b [256]float32) float64 {
	var dot, normA, normB float64
	for i := range a {
		dot += float64(a[i] * b[i])
		normA += float64(a[i] * a[i])
		normB += float64(b[i] * b[i])
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

func Identity(model string, request any) (string, string, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return "", "", err
	}
	query := model + "\n" + string(payload)
	sum := sha256.Sum256([]byte(query))
	return hex.EncodeToString(sum[:]), string(payload), nil
}

type RequestIdentity struct {
	ExactHash        string
	ScopeHash        string
	RequestJSON      string
	QueryText        string
	CacheEligible    bool
	SemanticEligible bool
}

func IdentifyRequest(model, provider, namespace string, requestJSON []byte) (RequestIdentity, error) {
	var request map[string]any
	if err := json.Unmarshal(requestJSON, &request); err != nil {
		return RequestIdentity{}, err
	}
	delete(request, "stream")
	canonical, err := json.Marshal(request)
	if err != nil {
		return RequestIdentity{}, err
	}
	base := strings.Join([]string{namespace, provider, model, string(canonical)}, "\n")
	exact := sha256.Sum256([]byte(base))

	identity := RequestIdentity{
		ExactHash:   hex.EncodeToString(exact[:]),
		RequestJSON: string(canonical),
	}

	messages, ok := request["messages"].([]any)
	if !ok {
		return identity, nil
	}
	if tools, exists := request["tools"]; exists && tools != nil {
		if toolList, ok := tools.([]any); !ok || len(toolList) > 0 {
			return identity, nil
		}
	}
	if choice, exists := request["tool_choice"]; exists && choice != nil && choice != "none" {
		return identity, nil
	}
	for _, rawMessage := range messages {
		if message, ok := rawMessage.(map[string]any); ok {
			if message["role"] == "tool" {
				return identity, nil
			}
			if _, hasToolCalls := message["tool_calls"]; hasToolCalls {
				return identity, nil
			}
		}
	}
	identity.CacheEligible = true
	if len(messages) != 1 {
		return identity, nil
	}
	message, ok := messages[0].(map[string]any)
	if !ok || message["role"] != "user" {
		return identity, nil
	}
	query, ok := message["content"].(string)
	if !ok || query == "" {
		return identity, nil
	}
	temperature, hasTemperature := request["temperature"].(float64)
	if hasTemperature && temperature != 0 {
		return identity, nil
	}
	scopeRequest := make(map[string]any, len(request))
	for key, value := range request {
		scopeRequest[key] = value
	}
	scopeMessage := make(map[string]any, len(message))
	for key, value := range message {
		scopeMessage[key] = value
	}
	scopeMessage["content"] = "__nanogate_semantic_query__"
	scopeMessages := []any{scopeMessage}
	scopeRequest["messages"] = scopeMessages
	scopeJSON, err := json.Marshal(scopeRequest)
	if err != nil {
		return RequestIdentity{}, err
	}
	scope := sha256.Sum256([]byte(strings.Join([]string{namespace, provider, model, string(scopeJSON)}, "\n")))
	identity.ScopeHash = hex.EncodeToString(scope[:])
	identity.QueryText = query
	identity.SemanticEligible = true
	return identity, nil
}
