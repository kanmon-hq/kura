package entity

import (
	"encoding/json"
	"testing"
)

func TestExtractAnthropicStreamUsage(t *testing.T) {
	var usage *AnthropicUsage

	// 1. message_start イベント
	startChunk := []byte(`data: {"type":"message_start","message":{"id":"msg_123","model":"claude-3-7-sonnet-20250219","usage":{"input_tokens":1500,"output_tokens":1,"cache_creation_input_tokens":1000,"cache_read_input_tokens":500}}}` + "\n\n")
	var updated bool
	usage, updated = ExtractAnthropicStreamUsage(startChunk, usage)
	if !updated {
		t.Fatalf("expected usage to be updated on message_start")
	}
	if usage.InputTokens != 1500 {
		t.Errorf("expected 1500 input tokens, got %d", usage.InputTokens)
	}
	if usage.CacheCreationInputTokens != 1000 {
		t.Errorf("expected 1000 cache creation tokens, got %d", usage.CacheCreationInputTokens)
	}
	if usage.CacheReadInputTokens != 500 {
		t.Errorf("expected 500 cache read tokens, got %d", usage.CacheReadInputTokens)
	}

	// 2. 他のチャンク (content_block_delta 等)
	deltaChunk := []byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n")
	usage, updated = ExtractAnthropicStreamUsage(deltaChunk, usage)
	if updated {
		t.Errorf("did not expect usage update on content_block_delta")
	}

	// 3. message_delta イベント
	msgDeltaChunk := []byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":350}}` + "\n\n")
	usage, updated = ExtractAnthropicStreamUsage(msgDeltaChunk, usage)
	if !updated {
		t.Fatalf("expected usage to be updated on message_delta")
	}
	if usage.OutputTokens != 350 {
		t.Errorf("expected 350 output tokens, got %d", usage.OutputTokens)
	}

	// 4. 合計トークン数の計算
	total := usage.TotalTokens()
	// 1500 + 350 + 1000 + 500 = 3350
	if total != 3350 {
		t.Errorf("expected total tokens 3350, got %d", total)
	}
}

func TestRewriteMessagesModel(t *testing.T) {
	origJSON := []byte(`{
		"model": "planner",
		"messages": [{"role":"user","content":"Hi"}],
		"max_tokens": 1024,
		"tools": [{"name":"get_weather","description":"Get weather"}],
		"thinking": {"type":"enabled","budget_tokens":2048}
	}`)

	rewritten, err := RewriteMessagesModel(origJSON, "global.anthropic.claude-3-7-sonnet-20250219-v1:0")
	if err != nil {
		t.Fatalf("unexpected error rewriting model: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(rewritten, &parsed); err != nil {
		t.Fatalf("failed to unmarshal rewritten json: %v", err)
	}

	if parsed["model"] != "global.anthropic.claude-3-7-sonnet-20250219-v1:0" {
		t.Errorf("expected rewritten model to be global.anthropic.claude-3-7-sonnet-20250219-v1:0, got %v", parsed["model"])
	}

	// 他のフィールドが欠損なく保持されているか検証
	if _, ok := parsed["tools"]; !ok {
		t.Errorf("tools field was lost in rewrite")
	}
	if _, ok := parsed["thinking"]; !ok {
		t.Errorf("thinking field was lost in rewrite")
	}

	// bedrock/ プレフィックスの自動除去
	rewrittenBedrock, err := RewriteMessagesModel(origJSON, "bedrock/anthropic.claude-3-5-sonnet-20241022-v2:0")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var parsedBedrock map[string]any
	_ = json.Unmarshal(rewrittenBedrock, &parsedBedrock)
	if parsedBedrock["model"] != "anthropic.claude-3-5-sonnet-20241022-v2:0" {
		t.Errorf("expected bedrock/ prefix removed, got %v", parsedBedrock["model"])
	}
}
