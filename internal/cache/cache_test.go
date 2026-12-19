package cache

import (
	"encoding/json"
	"testing"
)

func TestLocalHashingEmbedderSimilarity(t *testing.T) {
	embedder := LocalHashingEmbedder{}
	a, _ := embedder.Embed("restart the database migration and show error")
	b, _ := embedder.Embed("restart database migration show the error")
	c, _ := embedder.Embed("summarize quarterly revenue")
	if Cosine(a, b) < Cosine(a, c) {
		t.Fatal("similar prompts should have higher cosine similarity")
	}
}

func TestIdentifyRequestSeparatesExactAndSemanticScope(t *testing.T) {
	first, err := IdentifyRequest("model-a", "provider-a", "tenant-a", []byte(
		`{"model":"model-a","temperature":0,"max_tokens":100,"messages":[{"role":"user","content":"where is the cafe?"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	similarPrompt, err := IdentifyRequest("model-a", "provider-a", "tenant-a", []byte(
		`{"model":"model-a","temperature":0,"max_tokens":100,"messages":[{"role":"user","content":"where is the cafe nearby?"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	differentLimit, err := IdentifyRequest("model-a", "provider-a", "tenant-a", []byte(
		`{"model":"model-a","temperature":0,"max_tokens":200,"messages":[{"role":"user","content":"where is the cafe nearby?"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if first.ExactHash == similarPrompt.ExactHash {
		t.Fatal("different prompts shared an exact cache identity")
	}
	if first.ScopeHash != similarPrompt.ScopeHash {
		t.Fatal("eligible similar prompts should share semantic scope")
	}
	if first.ScopeHash == differentLimit.ScopeHash {
		t.Fatal("different output limits shared semantic scope")
	}

	var request map[string]any
	if err := json.Unmarshal([]byte(first.RequestJSON), &request); err != nil {
		t.Fatal(err)
	}
	if _, ok := request["max_tokens"]; !ok {
		t.Fatal("cache identity omitted max_tokens")
	}
}

func TestIdentifyRequestDisablesSemanticCacheForConversationContext(t *testing.T) {
	identity, err := IdentifyRequest("model-a", "provider-a", "tenant-a", []byte(
		`{"model":"model-a","messages":[{"role":"system","content":"private context"},{"role":"user","content":"hello"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if identity.SemanticEligible {
		t.Fatal("multi-message request must not be semantically cached")
	}
}

func TestIdentifyRequestDisablesCachingForToolRequests(t *testing.T) {
	identity, err := IdentifyRequest("model-a", "provider-a", "tenant-a", []byte(
		`{"model":"model-a","messages":[{"role":"user","content":"run this tool"}],"tools":[{"type":"function","function":{"name":"run"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if identity.CacheEligible || identity.SemanticEligible {
		t.Fatal("tool request must bypass both exact and semantic cache")
	}
}
