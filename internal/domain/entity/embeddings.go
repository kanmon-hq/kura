package entity

// EmbeddingRequest は OpenAI 互換の Embeddings リクエスト構造体
type EmbeddingRequest struct {
	Model          string  `json:"model"`
	Input          any     `json:"input"` // string または []string または []int
	EncodingFormat *string `json:"encoding_format,omitempty"`
	Dimensions     *int    `json:"dimensions,omitempty"`
	User           string  `json:"user,omitempty"`
}

// EmbeddingData は個々の埋め込みベクトルデータ
type EmbeddingData struct {
	Object    string    `json:"object"` // "embedding"
	Index     int       `json:"index"`
	Embedding []float64 `json:"embedding"`
}

// EmbeddingUsage は Embeddings API のトークン消費情報
type EmbeddingUsage struct {
	PromptTokens int `json:"prompt_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// EmbeddingResponse は OpenAI 互換の Embeddings レスポンス構造体
type EmbeddingResponse struct {
	Object string          `json:"object"` // "list"
	Data   []EmbeddingData `json:"data"`
	Model  string          `json:"model"`
	Usage  EmbeddingUsage  `json:"usage"`
}
