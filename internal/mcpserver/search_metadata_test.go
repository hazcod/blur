package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type searchMetadataReader func(context.Context, string, json.RawMessage) (json.RawMessage, error)

func (f searchMetadataReader) Call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	return f(ctx, method, params)
}

func TestMCPPreservesVisitTimePartialCoverageAndPendingIndex(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	serverSide, clientSide := mcp.NewInMemoryTransports()
	server := New(searchMetadataReader(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"results":[{"source_id":"source-one","app_id":"reader.app","excerpt":"Mira owns the rollback.","captured_at":"2026-11-12T14:00:00Z","partial_capture":true},{"source_id":"source-two","app_id":"reader.app","excerpt":"Legacy memory with unknown capture time.","capture_time_unknown":true}],"truncated":false,"indexing_pending":true,"coverage_limited":true}`), nil
	}))
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, serverSide) }()
	t.Cleanup(func() { cancel(); <-done }) //nolint:errcheck // Cleanup waits for the canceled server; assertions inspect the RPC result.
	client, err := mcp.NewClient(&mcp.Implementation{Name: "metadata-test"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func(close func() error) { _ = close() }(client.Close)
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "search_memory", Arguments: map[string]any{"query": "Mira yesterday"}})
	if err != nil || result.IsError {
		t.Fatalf("valid memory metadata was rejected: %+v %v", result, err)
	}
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		Results []struct {
			CapturedAt  string `json:"captured_at"`
			Partial     bool   `json:"partial_capture"`
			TimeUnknown bool   `json:"capture_time_unknown"`
		} `json:"results"`
		Pending bool `json:"indexing_pending"`
		Limited bool `json:"coverage_limited"`
	}
	if json.Unmarshal(encoded, &output) != nil || len(output.Results) != 2 || output.Results[0].CapturedAt != "2026-11-12T14:00:00Z" || !output.Results[0].Partial || !output.Pending || !output.Limited || !output.Results[1].TimeUnknown || output.Results[1].CapturedAt != "" {
		t.Fatalf("MCP discarded useful scope/coverage metadata: %s", encoded)
	}
}

// When nothing in the period a query named matches, Blur returns what the
// words match at any time. The tool must pass that on, in the structured
// result and in the text an agent reads first, or a row from another day is
// taken as an answer about the day that was asked for.
func TestMCPSearchSaysWhenResultsAreNotFromTheNamedPeriod(t *testing.T) {
	call := func(t *testing.T, response string) (*mcp.CallToolResult, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		serverSide, clientSide := mcp.NewInMemoryTransports()
		server := New(searchMetadataReader(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(response), nil
		}))
		done := make(chan error, 1)
		go func() { done <- server.Run(ctx, serverSide) }()
		t.Cleanup(func() { cancel(); <-done }) //nolint:errcheck // Cleanup waits for the canceled server.
		client, err := mcp.NewClient(&mcp.Implementation{Name: "period-test"}, nil).Connect(ctx, clientSide, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "search_memory", Arguments: map[string]any{"query": "dinner saturday"}})
		if err != nil {
			t.Fatal(err)
		}
		text := ""
		for _, content := range result.Content {
			if part, ok := content.(*mcp.TextContent); ok {
				text += part.Text
			}
		}
		return result, text
	}
	const row = `{"source_id":"source-one","app_id":"chat.app","excerpt":"Birthday dinner on Saturday 21 November.","captured_at":"2026-11-11T18:05:00Z"}`
	result, text := call(t, `{"results":[`+row+`],"truncated":false,"outside_time_scope":"on Saturday 14 November"}`)
	if result.IsError {
		t.Fatalf("a result from outside the named period was rejected: %s", text)
	}
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		Outside string `json:"outside_time_scope"`
	}
	if json.Unmarshal(encoded, &output) != nil || output.Outside != "on Saturday 14 November" {
		t.Fatalf("the structured result lost the period: %s", encoded)
	}
	if want := "Nothing matched on Saturday 14 November; these results are from any time."; !strings.Contains(text, want) {
		t.Fatalf("the summary does not say the results are from another time: %q", text)
	}
	if _, plain := call(t, `{"results":[`+row+`],"truncated":false}`); strings.Contains(plain, "from any time") {
		t.Fatalf("an ordinary result claims to be from outside a period: %q", plain)
	}
	// A period that cannot be shown is not dropped silently.
	if bad, _ := call(t, `{"results":[`+row+`],"truncated":false,"outside_time_scope":"`+strings.Repeat("x", 65)+`"}`); !bad.IsError {
		t.Fatal("an oversized period was accepted")
	}
}
