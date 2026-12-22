package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSearchMemoryFilterInputs(t *testing.T) {
	var asked []string
	reply := `{"results":[],"truncated":false,"hint":"Nothing matched with the app filter."}`
	client, ctx := parityTestSession(t, searchMetadataReader(func(_ context.Context, _ string, params json.RawMessage) (json.RawMessage, error) {
		asked = append(asked, string(params))
		return json.RawMessage(reply), nil
	}))
	tools, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "search_memory" {
			continue
		}
		in, _ := json.Marshal(tool.InputSchema)
		out, _ := json.Marshal(tool.OutputSchema)
		for _, name := range []string{`"app":`, `"domain":`, `"from":`, `"to":`, `"sort":`, `"additionalProperties":false`} {
			if !strings.Contains(string(in), name) {
				t.Errorf("input schema lacks %s", name)
			}
		}
		if !strings.Contains(string(out), `"hint":`) {
			t.Error("output schema lacks hint")
		}
		for _, phrase := range []string{"app, domain, from, to", "newest", "hint"} {
			if !strings.Contains(tool.Description, phrase) {
				t.Errorf("description lacks %q", phrase)
			}
		}
	}

	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "search_memory", Arguments: map[string]any{"query": "launch", "app": "Mail", "domain": "Example.com", "from": "2026-11-01", "to": "2026-11-02T10:00:00Z", "sort": "newest"}})
	if err != nil || result.IsError {
		t.Fatalf("filtered search failed: %+v %v", result, err)
	}
	want := `{"query":"launch","limit":20,"app":"Mail","domain":"Example.com","from":"2026-11-01","to":"2026-11-02T10:00:00Z","sort":"newest"}`
	if len(asked) != 1 || asked[0] != want {
		t.Fatalf("RPC got %v, want %s", asked, want)
	}
	text, _ := result.Content[0].(*mcp.TextContent)
	encoded, _ := json.Marshal(result.StructuredContent)
	if text == nil || !strings.Contains(text.Text, "app filter") || !strings.Contains(string(encoded), `"hint"`) {
		t.Fatalf("hint lost: %+v %s", text, encoded)
	}

	for args, say := range map[string]string{
		`{"query":"x","from":"last week"}`:                       "from must be",
		`{"query":"x","to":"2026-13-01"}`:                        "to must be",
		`{"query":"x","from":"2026-11-15","to":"2026-11-14"}`:    "from is later than to",
		`{"query":"x","domain":"https://example.com/page"}`:      "domain must be",
		`{"query":"x","app":""}`:                                 "app must be",
		`{"query":"x","sort":"oldest"}`:                          "sort must be",
		`{"query":"x","from":""}`:                                "from must be",
		`{"query":"x","app":"` + strings.Repeat("a", 129) + `"}`: "app must be",
	} {
		bad, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "search_memory", Arguments: json.RawMessage(args)})
		if err != nil || !bad.IsError {
			t.Errorf("%s was accepted: %+v %v", args, bad, err)
			continue
		}
		if message, _ := bad.Content[0].(*mcp.TextContent); message == nil || !strings.Contains(message.Text, say) {
			t.Errorf("%s: message %+v, want %q", args, message, say)
		}
	}
	if len(asked) != 1 {
		t.Fatalf("invalid arguments reached Blur: %v", asked)
	}

	reply = `{"results":[],"truncated":false,"hint":"` + strings.Repeat("x", 201) + `"}`
	if long, _ := client.CallTool(ctx, &mcp.CallToolParams{Name: "search_memory", Arguments: map[string]any{"query": "x"}}); !long.IsError {
		t.Error("an oversized hint was passed on")
	}
}
