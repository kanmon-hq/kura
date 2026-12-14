# Billing Model & Quota Control Specification

**English** | [日本語](ja/billing-and-quota.md)

## 1. Overview

Kura tracks real-time token usage (`Prompt`, `Completion`, `Cached Input`, `Reasoning`) per service and tenant and computes estimated USD spend using an external pricing table (`pricing.json`).  
When monthly spend reaches the configured cap, Kura blocks subsequent requests automatically to prevent runaway LLM bills.

---

## 2. Billing Plan Types (`BillingType`)

Each service or tenant can be assigned one of two billing modes:

| Plan (`billing_type`) | Limit (`cost_limit`) | Behavior |
| :--- | :--- | :--- |
| **`pay_as_you_go`** (`payg`) | Optional (`0` or positive USD) | Tracks tokens and USD cost in real time; when `cost_limit` is `0`, requests are never blocked. |
| **`capped`** | Positive USD value (e.g. `50.0`) | When current-month spend reaches `cost_limit`, subsequent requests are immediately rejected with **HTTP `429 Too Many Requests`** (`quota_exceeded`). |

---

## 3. Cost Calculation & Pricing Table (`pricing.json`)

After each request completes (or on the final chunk of an SSE stream), Kura extracts official token counts from the provider's `usage` payload and calculates USD cost using `pricing.json`.

### 3.1 Unit Prices (USD per 1M Tokens)

- `input_cost`: Standard prompt input token price
- `output_cost`: Completion output token price
- `cached_input_cost`: Prompt-cache hit discounted input price (falls back to `input_cost` if omitted)
- `reasoning_cost`: Reasoning / thinking token price (falls back to `output_cost` if omitted)

### 3.2 Formula

$$\text{Cost (USD)} = \frac{\text{PromptTokens} \times \text{InputPrice} + \text{CompletionTokens} \times \text{OutputPrice} + \text{CachedTokens} \times \text{CachedPrice} + \text{ReasoningTokens} \times \text{ReasoningPrice}}{1,000,000}$$

### 3.3 Unknown Model Policy (`UNKNOWN_MODEL_POLICY`)

- `warn` (default): Logs a warning and applies fallback unit pricing (Input: `$1.00` / Output: `$3.00` per 1M tokens).
- `reject`: Immediately rejects the request with `400 Bad Request`.

---

## 4. Response Headers

Every proxied completion response includes real-time usage and quota headers:

| Header | Description | Example |
| :--- | :--- | :--- |
| `X-Billing-Type` | Active billing plan | `pay_as_you_go` or `capped` |
| `X-Quota-Limit-Tokens` | Monthly token limit | `1000000` or `unlimited` |
| `X-Quota-Remaining-Tokens` | Remaining tokens for the current month | `854200` or `unlimited` |
| `X-Monthly-Usage-Tokens` | Cumulative tokens consumed this month | `145800` |
| `X-Monthly-Usage-Cost` | Cumulative estimated cost this month (USD) | `$0.44` |
| `X-Request-ID` | Unique request trace UUID | `4a3b7c2d-98e1-4567-a890-123456789abc` |
