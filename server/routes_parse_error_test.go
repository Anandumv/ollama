package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ollama/ollama/api"
	gguftest "github.com/ollama/ollama/internal/testutil/gguf"
	"github.com/ollama/ollama/llm"
	"github.com/ollama/ollama/middleware"
	"github.com/ollama/ollama/openai"
)

// malformedToolCall is invalid JSON, which the qwen3 parser rejects even when
// the request has no tools.
const malformedToolCall = "<tool_call>\n{\"name\": \"write_file\", \"arguments\": {\"path\": }}\n</tool_call>"

func TestChatParseErrorMidStreamDoesNotWedge(t *testing.T) {
	gin.SetMode(gin.TestMode)

	secondChunkReturned := make(chan struct{})

	mock := mockRunner{
		CompletionFn: func(ctx context.Context, r llm.CompletionRequest, fn func(llm.CompletionResponse)) error {
			fn(llm.CompletionResponse{Content: malformedToolCall})
			// The chunk after the failed parse is the one that wedges.
			fn(llm.CompletionResponse{Content: "trailing"})
			close(secondChunkReturned)
			fn(llm.CompletionResponse{Done: true, DoneReason: llm.DoneReasonStop})
			return nil
		},
	}

	s := newServerWithMockRunner(t, &mock)
	createParserModel(t, s, "parse-wedge", "qwen3")

	stream := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := createRequest(t, s.ChatHandler, api.ChatRequest{
			Model:    "parse-wedge",
			Messages: []api.Message{{Role: "user", Content: "hello"}},
			Stream:   &stream,
		})
		if w.Code != http.StatusInternalServerError {
			t.Errorf("expected 500 from parse failure, got %d: %s", w.Code, w.Body.String())
		}
	}()

	select {
	case <-secondChunkReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("completion callback blocked after a parse error")
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("chat handler did not return after a parse error")
	}
}

func TestGenerateParseErrorMidStreamDoesNotWedge(t *testing.T) {
	gin.SetMode(gin.TestMode)

	secondChunkReturned := make(chan struct{})

	mock := mockRunner{
		CompletionFn: func(ctx context.Context, r llm.CompletionRequest, fn func(llm.CompletionResponse)) error {
			fn(llm.CompletionResponse{Content: malformedToolCall})
			fn(llm.CompletionResponse{Content: "trailing"})
			close(secondChunkReturned)
			fn(llm.CompletionResponse{Done: true, DoneReason: llm.DoneReasonStop})
			return nil
		},
	}

	s := newServerWithMockRunner(t, &mock)
	createParserModel(t, s, "parse-wedge-gen", "qwen3")

	stream := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := createRequest(t, s.GenerateHandler, api.GenerateRequest{
			Model:  "parse-wedge-gen",
			Prompt: "hello",
			Stream: &stream,
		})
		if w.Code != http.StatusInternalServerError {
			t.Errorf("expected 500 from parse failure, got %d: %s", w.Code, w.Body.String())
		}
	}()

	select {
	case <-secondChunkReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("completion callback blocked after a parse error")
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("generate handler did not return after a parse error")
	}
}

func TestChatCutOffToolCall(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		call       = "<atem:function_calls>\n<atem:invoke name=\"write\">\n<atem:parameter name=\"path\">/a\n/b</atem:parameter>\n</atem:invoke>\n</atem:function_calls>"
		unfinished = "<atem:function_calls>\n<atem:invoke name=\"write\">\n<atem:parameter name=\"text\">For example:\n"
	)
	for _, tt := range []struct {
		reply       string
		reason      llm.DoneReason
		code, calls int
	}{
		{` to=write<|message|><atem:function_calls><atem:invoke name="write"><atem:parameter name="path">/a`, llm.DoneReasonLength, http.StatusOK, 0},
		{` to=write<|message|><atem:function_calls><atem:invoke name="write"><atem:parameter name="text">See </atem:function_calls>`, llm.DoneReasonLength, http.StatusOK, 0},
		{" to=write<|message|>" + call + "<atem:function_calls>\n<atem:inv", llm.DoneReasonLength, http.StatusOK, 1},
		{" to=write<|message|>" + call + "<atem:func", llm.DoneReasonLength, http.StatusOK, 1},
		// Either a file that shows a whole call and is cut off, or a finished one
		// that shows the start of a call. Only the token limit tells.
		{" to=write<|message|>" + unfinished + call, llm.DoneReasonLength, http.StatusOK, 0},
		{" to=write<|message|>" + unfinished + call, llm.DoneReasonStop, http.StatusOK, 1},
		{" to=write<|message|>" + unfinished + strings.Replace(call, "/b", "<|eom|> to=user<|message|>/b", 1), llm.DoneReasonLength, http.StatusOK, 0},
		{" to=write<|message|>" + strings.TrimSuffix(call, "</atem:function_calls>") + "<atem:invoke", llm.DoneReasonLength, http.StatusOK, 1},
		{` to=write<|message|><atem:function_calls><atem:invoke name="write"><atem:parameter name="path">/a`, llm.DoneReasonStop, http.StatusInternalServerError, 0},
		// The token limit doesn't excuse a call that isn't cut off.
		{" to=write<|message|>" + strings.Replace(call, "/b", "</atem:parameter><atem:parameter name=\"path\">/b", 1), llm.DoneReasonLength, http.StatusInternalServerError, 0},
	} {
		mock := mockRunner{
			CompletionFn: func(ctx context.Context, r llm.CompletionRequest, fn func(llm.CompletionResponse)) error {
				fn(llm.CompletionResponse{Content: tt.reply, Done: true, DoneReason: tt.reason})
				return nil
			},
		}
		s := newServerWithMockRunner(t, &mock)
		createParserModel(t, s, "cut-off", "glimmer")

		stream := false
		w := createRequest(t, s.ChatHandler, api.ChatRequest{
			Model:    "cut-off",
			Messages: []api.Message{{Role: "user", Content: "hello"}},
			Tools:    api.Tools{{Function: api.ToolFunction{Name: "write"}}},
			Stream:   &stream,
		})
		if w.Code != tt.code {
			t.Errorf("%q, done reason %s: got %d, want %d: %s", tt.reply, tt.reason, w.Code, tt.code, w.Body.String())
		}
		if tt.code != http.StatusOK {
			continue
		}
		var resp api.ChatResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Message.ToolCalls) != tt.calls || resp.Message.Content != "" {
			t.Errorf("%q, done reason %s: got %d calls and %q, want %d calls", tt.reply, tt.reason, len(resp.Message.ToolCalls), resp.Message.Content, tt.calls)
		}
	}
}

func TestChatGemma4BracelessToolCallError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const rawCall = `call:python3:~/tools/calc.py calc "17 * 23"`
	mock := mockRunner{
		CompletionFn: func(ctx context.Context, r llm.CompletionRequest, fn func(llm.CompletionResponse)) error {
			fn(llm.CompletionResponse{Content: "<|tool_call>" + rawCall + "<tool_call|>", Done: true, DoneReason: llm.DoneReasonStop})
			return nil
		},
	}

	s := newServerWithMockRunner(t, &mock)
	createParserModel(t, s, "gemma4-braceless", "gemma4")

	tools := api.Tools{{Type: "function", Function: api.ToolFunction{Name: "terminal"}}}
	stream := false

	t.Run("native", func(t *testing.T) {
		w := createRequest(t, s.ChatHandler, api.ChatRequest{
			Model:    "gemma4-braceless",
			Messages: []api.Message{{Role: "user", Content: "What is 17 times 23?"}},
			Tools:    tools,
			Stream:   &stream,
		})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusBadRequest, w.Body.String())
		}

		var resp struct {
			Error   string `json:"error"`
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Type != "malformed_tool_call" {
			t.Errorf("type = %q, want malformed_tool_call", resp.Type)
		}
		if resp.Content != rawCall {
			t.Errorf("content = %q, want %q", resp.Content, rawCall)
		}
		if !strings.Contains(resp.Error, rawCall) || !strings.Contains(resp.Error, "expected '{' in tool call") {
			t.Errorf("error = %q, want the parse reason and raw call", resp.Error)
		}
	})

	t.Run("openai", func(t *testing.T) {
		router := gin.New()
		router.POST("/v1/chat/completions", middleware.ChatMiddleware(), s.ChatHandler)
		body := `{"model":"gemma4-braceless","stream":false,"messages":[{"role":"user","content":"What is 17 times 23?"}],"tools":[{"type":"function","function":{"name":"terminal","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}]}`
		w := NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusBadRequest, w.Body.String())
		}

		var resp openai.ErrorResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Error.Type != "invalid_request_error" {
			t.Errorf("type = %q, want invalid_request_error", resp.Error.Type)
		}
		if resp.Error.Code == nil || *resp.Error.Code != "malformed_tool_call" {
			t.Errorf("code = %v, want malformed_tool_call", resp.Error.Code)
		}
		if !strings.Contains(resp.Error.Message, rawCall) {
			t.Errorf("message = %q, want the raw call", resp.Error.Message)
		}
	})
}

func createParserModel(t *testing.T, s *Server, name, parser string) {
	t.Helper()

	kv := gguftest.KV{
		"general.architecture":          "llama",
		"llama.block_count":             uint32(1),
		"llama.context_length":          uint32(8192),
		"llama.embedding_length":        uint32(4096),
		"llama.attention.head_count":    uint32(32),
		"llama.attention.head_count_kv": uint32(8),
		"tokenizer.ggml.tokens":         []string{""},
		"tokenizer.ggml.scores":         []float32{0},
		"tokenizer.ggml.token_type":     []int32{0},
	}
	_, digest := createBinFile(t, kv, []*gguftest.Tensor{
		{Name: "token_embd.weight", Shape: []uint64{1}, WriterTo: bytes.NewReader(make([]byte, 4))},
	})

	stream := false
	w := createRequest(t, s.CreateHandler, api.CreateRequest{
		Model:  name,
		Files:  map[string]string{"file.gguf": digest},
		Parser: parser,
		Stream: &stream,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("creating model: %d: %s", w.Code, w.Body.String())
	}
}
