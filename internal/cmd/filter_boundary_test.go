package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/futuretea/clickhouse-mcp-server/pkg/core/config"
	"github.com/futuretea/clickhouse-mcp-server/pkg/core/masking"
	"github.com/futuretea/clickhouse-mcp-server/pkg/toolset"
	clickhousetoolset "github.com/futuretea/clickhouse-mcp-server/pkg/toolset/clickhouse"
)

func TestConfigCheckRejectsBlankFilters(t *testing.T) {
	for _, filter := range []struct{ field, flag string }{
		{"enabled_tools", "--enabled-tools"},
		{"disabled_tools", "--disabled-tools"},
		{"enabled_domains", "--enable-domains"},
		{"disabled_domains", "--disable-domains"},
	} {
		t.Run(filter.field, func(t *testing.T) {
			clearConfigEnvironment(t)
			setConfigCheckAddress(t, "127.0.0.1:8123")
			for _, tc := range []struct{ name, yaml, env, flag string }{
				{name: "YAML list", yaml: `["", " "]`},
				{name: "YAML scalar", yaml: `" "`},
				{name: "environment whitespace", env: " "},
				{name: "environment separators", env: ","},
				{name: "flag whitespace", flag: " "},
				{name: "flag separators", flag: ","},
				{name: "flag single empty entry", flag: `""`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					args := []string{"config", "check"}
					if tc.yaml != "" {
						path := writeConfigCheckYAML(t, filter.field+": "+tc.yaml+"\n")
						args = append(args, "--config", path)
					}
					if tc.env != "" {
						t.Setenv("MCP_"+strings.ToUpper(filter.field), tc.env)
					}
					if tc.flag != "" {
						args = append(args, filter.flag+"="+tc.flag)
					}
					_, _, err := runCommand(t, args...)
					want := "load config: " + filter.field + " contains no names"
					if err == nil || err.Error() != want {
						t.Fatalf("config check error = %v, want %q", err, want)
					}
				})
			}
		})
	}
}

func TestEmptyAndMixedToolFilters(t *testing.T) {
	clearConfigEnvironment(t)
	setConfigCheckAddress(t, "127.0.0.1:8123")
	const query = "clickhouse_query"
	for _, tc := range []struct {
		name string
		yaml string
		env  string
		args []string
		want []string
	}{
		{name: "empty YAML list", yaml: "[]", want: allClickHouseTools},
		{name: "empty environment preserves YAML", yaml: "[clickhouse_query]", want: []string{query}},
		{name: "explicit empty flag clears lower sources", yaml: "[clickhouse_query]", env: " ", args: []string{"--enabled-tools="}, want: allClickHouseTools},
		{name: "mixed YAML", yaml: `[" clickhouse_query ", ""]`, want: []string{query}},
		{name: "mixed environment overrides YAML", yaml: `[" "]`, env: "clickhouse_query, ", want: []string{query}},
		{name: "mixed flag", args: []string{"--enabled-tools=clickhouse_query,"}, want: []string{query}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MCP_ENABLED_TOOLS", tc.env)
			args := []string{"tools", "list", "--json"}
			if tc.yaml != "" {
				path := writeConfigCheckYAML(t, "enabled_tools: "+tc.yaml+"\n")
				args = append(args, "--config", path)
			}
			out, _, err := runCommand(t, append(args, tc.args...)...)
			if err != nil {
				t.Fatalf("tools list: %v", err)
			}
			if got := listedToolNames(t, out); !slices.Equal(got, tc.want) {
				t.Fatalf("tools = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRejectedToolArgumentsDoNotOpenTheBackend(t *testing.T) {
	clearConfigEnvironment(t)
	t.Setenv("MCP_CLICKHOUSE_ADDRESS", "127.0.0.1:1")
	opens := 0
	previous := runtimeToolsetsOverride
	runtimeToolsetsOverride = func(context.Context, *config.StaticConfig) ([]toolset.Toolset, error) {
		opens++
		return nil, fmt.Errorf("backend opened")
	}
	t.Cleanup(func() { runtimeToolsetsOverride = previous })

	cases := []struct {
		name    string
		tool    string
		payload string
		want    string
	}{
		{name: "empty query", tool: "clickhouse_query", payload: `{"query":""}`, want: "query is required"},
		{name: "blank query", tool: "clickhouse_query", payload: `{"query":" "}`, want: "query is required"},
		{name: "omitted query", tool: "clickhouse_query", payload: `{}`, want: "query is required"},
		{name: "null query", tool: "clickhouse_query", payload: `{"query":null}`, want: "query is required"},
		{name: "second statement", tool: "clickhouse_query", payload: `{"query":"SELECT 1; SELECT 2"}`, want: "exactly one"},
		{name: "zero max rows", tool: "clickhouse_query", payload: `{"query":"SELECT 1","max_rows":0}`, want: "positive integer"},
		{name: "blank database", tool: "clickhouse_list_tables", payload: `{"database":" "}`, want: "database must be a non-empty string"},
		{name: "null params", tool: "clickhouse_query", payload: `null`, want: "expected an object"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			opens = 0
			out, errOut, err := runCommand(t, "tools", "call", testCase.tool, "--params", testCase.payload)
			if opens != 0 {
				t.Fatalf("backend opens = %d, want 0; err=%v stdout=%q stderr=%q", opens, err, out, errOut)
			}
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("error = %v, want %q", err, testCase.want)
			}
		})
	}
}

func TestAcceptedToolCallStillOpensTheBackend(t *testing.T) {
	clearConfigEnvironment(t)
	t.Setenv("MCP_CLICKHOUSE_ADDRESS", "127.0.0.1:8123")
	client := &recordingQueryClient{columns: []string{"value"}, rows: [][]any{{"1"}}}
	bound := clickhousetoolset.NewToolsetWithClient("127.0.0.1:8123", "default", "", client, masking.Disabled())
	opens := 0
	previous := runtimeToolsetsOverride
	runtimeToolsetsOverride = func(context.Context, *config.StaticConfig) ([]toolset.Toolset, error) {
		opens++
		return []toolset.Toolset{bound}, nil
	}
	t.Cleanup(func() { runtimeToolsetsOverride = previous })

	out, errOut, err := runCommand(t, "tools", "call", "clickhouse_query", "--params", `{"query":"SELECT 1","unknown":null}`)
	if err != nil {
		t.Fatalf("tools call: %v stderr=%q", err, errOut)
	}
	if opens != 1 || client.query != "SELECT 1" || !strings.Contains(out, `"1"`) {
		t.Fatalf("opens=%d query=%q stdout=%q", opens, client.query, out)
	}
}

func TestMCPRejectsFiltersBeforeOpeningTheBackend(t *testing.T) {
	clearConfigEnvironment(t)
	setConfigCheckAddress(t, "127.0.0.1:8123")
	opens := 0
	previous := runtimeToolsetsOverride
	runtimeToolsetsOverride = func(context.Context, *config.StaticConfig) ([]toolset.Toolset, error) {
		opens++
		return nil, fmt.Errorf("backend opened")
	}
	t.Cleanup(func() { runtimeToolsetsOverride = previous })

	for _, tc := range []struct{ filter, want string }{
		{" ", "enabled_tools contains no names"},
		{"missing", "no tools registered"},
	} {
		_, _, err := runCommand(t, "mcp", "--enabled-tools="+tc.filter)
		if opens != 0 {
			t.Fatalf("filter %q: backend opens = %d, want 0", tc.filter, opens)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("filter %q: error = %v, want %q", tc.filter, err, tc.want)
		}
	}
}

var allClickHouseTools = []string{
	"clickhouse_list_databases",
	"clickhouse_list_tables",
	"clickhouse_describe_table",
	"clickhouse_query",
}

func listedToolNames(t *testing.T, out string) []string {
	t.Helper()
	var summaries []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(out), &summaries); err != nil {
		t.Fatalf("decode tools: %v out=%s", err, out)
	}
	names := make([]string, 0, len(summaries))
	for _, summary := range summaries {
		names = append(names, summary.Name)
	}
	return names
}
