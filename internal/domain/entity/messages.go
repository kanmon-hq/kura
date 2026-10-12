package entity

import (
	"bytes"
	"encoding/json"
	"strings"
)

// MessagesRequest は Anthropic Messages API のリクエストからモデル名やストリーム有無等を抽出するための軽量構造体
type MessagesRequest struct {
	Model     string `json:"model"`
	Stream    bool   `json:"stream,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
}

// AnthropicUsage は Anthropic Messages API のトークン使用量構造体 (Prompt Caching 対応)
type AnthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
}

// TotalTokens は全トークン合計（入力 + 出力 + キャッシュ作成 + キャッシュ読み込み）を返す
func (u *AnthropicUsage) TotalTokens() int64 {
	if u == nil {
		return 0
	}
	return int64(u.InputTokens + u.OutputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens)
}

// MessagesResponse は非ストリーミング時のレスポンスから usage を抽出するための軽量構造体
type MessagesResponse struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Role       string         `json:"role"`
	Model      string         `json:"model"`
	StopReason *string        `json:"stop_reason,omitempty"`
	Usage      AnthropicUsage `json:"usage"`
}

// MessageStartEvent はストリーミング message_start イベント用
type MessageStartEvent struct {
	Type    string `json:"type"`
	Message struct {
		ID    string         `json:"id"`
		Model string         `json:"model"`
		Usage AnthropicUsage `json:"usage"`
	} `json:"message"`
}

// MessageDeltaEvent はストリーミング message_delta イベント用
type MessageDeltaEvent struct {
	Type  string `json:"type"`
	Usage struct {
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// ExtractAnthropicStreamUsage は SSE チャンクまたは行から Usage 情報を抽出し、current を更新する
func ExtractAnthropicStreamUsage(chunk []byte, current *AnthropicUsage) (*AnthropicUsage, bool) {
	if current == nil {
		current = &AnthropicUsage{}
	}
	trimmed := bytes.TrimSpace(chunk)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return current, false
	}
	data := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return current, false
	}

	var rawType struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &rawType); err != nil {
		return current, false
	}

	updated := false
	if rawType.Type == "message_start" {
		var startEvt MessageStartEvent
		if err := json.Unmarshal(data, &startEvt); err == nil {
			current.InputTokens = startEvt.Message.Usage.InputTokens
			current.CacheCreationInputTokens = startEvt.Message.Usage.CacheCreationInputTokens
			current.CacheReadInputTokens = startEvt.Message.Usage.CacheReadInputTokens
			if startEvt.Message.Usage.OutputTokens > 0 {
				current.OutputTokens = startEvt.Message.Usage.OutputTokens
			}
			updated = true
		}
	} else if rawType.Type == "message_delta" {
		var deltaEvt MessageDeltaEvent
		if err := json.Unmarshal(data, &deltaEvt); err == nil {
			if deltaEvt.Usage.OutputTokens > 0 {
				current.OutputTokens = deltaEvt.Usage.OutputTokens
				updated = true
			}
		}
	}

	return current, updated
}

// RewriteMessagesModel はクライアントから届いた生 JSON 内の model フィールドを置換し、
// tools, messages, thinking などの他の任意フィールドを完全に維持する
func RewriteMessagesModel(bodyBytes []byte, targetModel string) ([]byte, error) {
	if len(bodyBytes) == 0 {
		return bodyBytes, nil
	}

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(bodyBytes, &rawMap); err != nil {
		return bodyBytes, err
	}

	// targetModel が bedrock/ プレフィックス付きの場合は除去して Bedrock ネイティブモデル名にする
	cleanModel := strings.TrimPrefix(targetModel, "bedrock/")
	modelVal, err := json.Marshal(cleanModel)
	if err != nil {
		return bodyBytes, err
	}

	rawMap["model"] = modelVal
	return json.Marshal(rawMap)
}
