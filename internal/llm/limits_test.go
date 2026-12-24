package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/braedonsaunders/ether/internal/config"
)

func TestSmallerBudgetReadsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		message       string
		input         int
		next, context int
	}{
		{"OpenAI", 400, "max_tokens is too large: 32768. This model supports at most 16384 completion tokens, whereas you provided 32768.", 100, 16384, 0},
		{"Anthropic", 400, "max_tokens: 32768 > 8192, which is the maximum allowed number of output tokens for the model", 100, 8192, 0},
		{"Gemini", 400, "Unable to submit request because it has a maxOutputTokens value of 32768 but the supported range is from 1 (inclusive) to 8193 (exclusive).", 100, 8192, 0},
		{"Groq", 400, "`max_tokens` must be less than or equal to `8192`, the maximum value for `max_tokens` is less than the `context_window` for this model", 100, 8192, 0},
		{"router without a route (#649)", 404, "No endpoints found for vendor/model. Every candidate endpoint was removed during routing", 100, 16384, 0},
		{"no money for so much", 402, "This request requires more credits, or fewer max_tokens. You requested up to 32768 tokens, but can only afford 5,120.", 100, 5120, 0},
		{"no money at all", 402, "This request requires more credits, or fewer max_tokens. You requested up to 32768 tokens, but can only afford 12.", 100, 0, 0},
		{"larger than a minute allows", 413, "Request too large for model on tokens per minute (TPM): Limit 12000, Requested 34768, please reduce your message size", 2000, 10000, 0},
		{"minute is used up", 429, "Rate limit reached on tokens per minute (TPM): Limit 90000, Used 88000, Requested 34768. Please try again in 20s.", 2000, 0, 0},
		{"small context", 400, "This model's maximum context length is 8192 tokens. However, you requested 34768 tokens (2000 in the messages, 32768 in the completion).", 1800, 6029, 8192},
		{"vLLM", 400, "'max_tokens' is too large: 32768. This model's maximum context length is 16384 tokens and your request has 5000 input tokens (32768 > 16384 - 5000).", 4000, 11057, 16384},
		{"question alone is too long", 400, "This model's maximum context length is 8192 tokens. However, you requested 42768 tokens (10000 in the messages, 32768 in the completion).", 9000, 0, 8192},
		{"no number", 422, "max_tokens is too large for this deployment", 100, 16384, 0},
		{"bad key", 401, "max_tokens: 1024 invalid key", 100, 0, 0},
		{"unknown model", 404, "model not found", 100, 0, 0},
		{"another mistake", 400, "messages.3: tool_use ids were found without tool_result blocks", 100, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if next, size := smallerBudget(tc.status, tc.message, startReplyTokens, tc.input); next != tc.next || size != tc.context {
				t.Fatalf("next budget %d, context %d; want %d, %d", next, size, tc.next, tc.context)
			}
		})
	}
}

// budgetServer accepts a reply budget of at most limit and keeps what was
// asked for.
func budgetServer(t *testing.T, limit int, refusal func(asked int) (int, string)) (*httptest.Server, func() []int) {
	var asked []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			MaxTokens  int `json:"max_tokens"`
			Completion int `json:"max_completion_tokens"`
			Output     int `json:"max_output_tokens"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Error(err)
		}
		budget := body.MaxTokens + body.Completion + body.Output
		asked = append(asked, budget)
		if budget == 0 || budget > limit {
			status, message := refusal(budget)
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": message}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"fine"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return server, func() []int { got := asked; asked = nil; return got }
}

func TestStreamStartsHighAndRemembersRefusal(t *testing.T) {
	server, asked := budgetServer(t, 8192, func(int) (int, string) {
		return http.StatusNotFound, "No endpoints found for vendor/model. Every candidate endpoint was removed during routing"
	})
	client := NewClient(ClientOptions{Config: config.LLM{Enabled: true, BaseURL: server.URL, Model: "vendor/model"}, HTTPClient: server.Client()})
	for i, want := range [][]int{{32768, 16384, 8192}, {8192}} {
		ch, err := client.StreamTools(t.Context(), toolReq())
		if err != nil {
			t.Fatal(err)
		}
		if events := collect(t, ch); events[0].Text != "fine" {
			t.Fatalf("events = %+v", events)
		}
		if got := asked(); !slices.Equal(got, want) {
			t.Fatalf("question %d asked for %v tokens, want %v", i+1, got, want)
		}
	}
	client.UpdateConfig(config.LLM{Enabled: true, BaseURL: server.URL, Model: "another"})
	if ch, err := client.StreamTools(t.Context(), toolReq()); err != nil {
		t.Fatal(err)
	} else {
		collect(t, ch)
	}
	if got := asked(); got[0] != startReplyTokens {
		t.Fatalf("another model started at %d", got[0])
	}
}

func TestStreamDoesNotRepeatOtherRefusals(t *testing.T) {
	server, asked := budgetServer(t, 0, func(int) (int, string) { return http.StatusUnauthorized, "invalid key" })
	client := NewClient(ClientOptions{Config: config.LLM{Enabled: true, BaseURL: server.URL, Model: "m"}, HTTPClient: server.Client()})
	ch, err := client.StreamTools(t.Context(), toolReq())
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if ev.Kind == EventDone {
			t.Fatal("a refused request ended well")
		}
	}
	if got := asked(); len(got) != 1 {
		t.Fatalf("asked %d times", len(got))
	}
}

func TestReplyBudgetFitsSmallContext(t *testing.T) {
	client := NewClient(ClientOptions{Config: config.LLM{Enabled: true, BaseURL: "https://test.invalid", Model: "local"}})
	cfg := client.config()
	client.limits.entry(cfg).Context = 8192
	for input, want := range map[int]int{1000: 6783, 5000: 2783, 7900: 1024, 20_000: 1024} {
		if got := client.replyBudget(cfg, 0, input); got != want {
			t.Errorf("beside %d tokens: %d, want %d", input, got, want)
		}
	}
	if got := client.replyBudget(cfg, 500, 1000); got != 500 {
		t.Errorf("the caller's own number became %d", got)
	}
}

func TestLimitsFromServices(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model string
		answers               map[string]string
		want                  ModelLimits
	}{
		{"OpenRouter", "", "vendor/model", map[string]string{"/v1/models": `{"data":[{"id":"other","context_length":1},{"id":"vendor/model","context_length":131072,"top_provider":{"context_length":65536,"max_completion_tokens":16384}}]}`}, ModelLimits{65536, 16384}},
		{"Groq", "", "m", map[string]string{"/v1/models": `{"data":[{"id":"m","context_window":131072,"max_completion_tokens":32768}]}`}, ModelLimits{131072, 32768}},
		{"vLLM", "", "m", map[string]string{"/v1/models": `{"data":[{"id":"m","max_model_len":16384}]}`}, ModelLimits{16384, 0}},
		{"LM Studio", "lmstudio", "vendor/m", map[string]string{"/api/v0/models/vendor/m": `{"id":"vendor/m","max_context_length":131072,"loaded_context_length":8192}`}, ModelLimits{8192, 0}},
		{"LM Studio before loading", "lmstudio", "m", map[string]string{"/api/v0/models/m": `{"id":"m","max_context_length":131072}`}, ModelLimits{}},
		{"Ollama", "ollama", "m", map[string]string{"/api/ps": `{"models":[{"name":"m:latest","context_length":4096}]}`}, ModelLimits{4096, 0}},
		{"Ollama before loading", "ollama", "m", map[string]string{"/api/ps": `{"models":[]}`, "/api/show": `{"parameters":"stop \"x\"\nnum_ctx                        16384"}`}, ModelLimits{16384, 0}},
		{"llama.cpp", "", "m", map[string]string{"/props": `{"default_generation_settings":{"n_ctx":8192}}`}, ModelLimits{8192, 0}},
		{"nobody says", "", "m", nil, ModelLimits{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				answer, ok := tc.answers[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, answer)
			}))
			defer server.Close()
			client := NewClient(ClientOptions{Config: config.LLM{Enabled: true, Provider: tc.provider, BaseURL: server.URL + "/v1", Model: tc.model}, HTTPClient: server.Client()})
			if got := client.Limits(t.Context()); got != tc.want {
				t.Fatalf("limits = %+v, want %+v", got, tc.want)
			}
			before := calls
			client.Limits(t.Context())
			if calls != before {
				t.Fatal("the service was asked again at once")
			}
		})
	}
}

func TestLimitsFromHostedServices(t *testing.T) {
	for provider, tc := range map[string]struct{ path, answer string }{
		"anthropic": {"/v1/models/claude-new", `{"id":"claude-new","max_input_tokens":1000000,"max_tokens":128000}`},
		"google":    {"/v1beta/models/claude-new", `{"name":"models/claude-new","inputTokenLimit":1000000,"outputTokenLimit":128000}`},
	} {
		client := NewClient(ClientOptions{Config: config.LLM{Enabled: true, Provider: provider, APIKey: "k", Model: "claude-new"},
			HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != tc.path || strings.Contains(r.URL.RawQuery, "k") {
					return nil, fmt.Errorf("unexpected request %s", r.URL)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.answer))}, nil
			})}})
		if got := client.Limits(t.Context()); got != (ModelLimits{1_000_000, 128_000}) {
			t.Errorf("%s: %+v", provider, got)
		}
		if got := client.moreRoom(client.config(), startReplyTokens, 100); got != 65536 {
			t.Errorf("%s: a cut-off reply gets %d", provider, got)
		}
		if got := client.moreRoom(client.config(), 128_000, 100); got != 0 {
			t.Errorf("%s: more than the model has: %d", provider, got)
		}
	}
}
