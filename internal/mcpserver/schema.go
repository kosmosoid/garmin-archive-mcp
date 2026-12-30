package mcpserver

import (
	"context"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const schemaDesc = "Describes the SQLite tables of the archive: for every table its columns with SQL type and description (units, meaning), " +
	"read from schema_docs. Also returns raw_endpoints: data that exists only in raw JSON form. " +
	"Units are SI as in the Garmin API (metres, seconds, m/s, kg, kcal); *_utc is RFC3339 UTC, *_local is local wall-clock time. Dates are YYYY-MM-DD."

// onlyRawEndpoints are archived but not flattened into derived tables.
var onlyRawEndpoints = []string{"nutrition", "menstrual_summary", "menstrual_day", "wellness_activities", "user_summary", "activity_workouts", "activity_search"}

func (t *tools) schema(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, obj, error) {
	names, err := queryMaps(ctx, t.db, `SELECT DISTINCT table_name FROM schema_docs ORDER BY table_name`)
	if err != nil {
		return nil, nil, err
	}
	tables := []obj{}
	for _, n := range names {
		name := n["table_name"].(string)
		docs, err := queryMaps(ctx, t.db, `SELECT column_name, description FROM schema_docs WHERE table_name=?`, name)
		if err != nil {
			return nil, nil, err
		}
		desc := map[string]string{}
		for _, d := range docs {
			desc[d["column_name"].(string)], _ = d["description"].(string)
		}
		// pragma_table_info gives column order and SQL types.
		cols, err := queryMaps(ctx, t.db, `SELECT name, type FROM pragma_table_info(?) ORDER BY cid`, name)
		if err != nil {
			return nil, nil, err
		}
		out := []obj{}
		for _, c := range cols {
			cn := c["name"].(string)
			out = append(out, obj{"name": cn, "type": c["type"], "description": desc[cn]})
		}
		tables = append(tables, obj{"table": name, "columns": out})
	}

	present, err := queryMaps(ctx, t.db, `SELECT DISTINCT endpoint FROM raw_latest_nonempty ORDER BY endpoint`)
	if err != nil {
		return nil, nil, err
	}
	have := []string{}
	for _, p := range present {
		have = append(have, p["endpoint"].(string))
	}
	return nil, obj{
		"tables": tables,
		"raw_endpoints": obj{
			"note": "These endpoints are only available in raw form (no derived table): " +
				strings.Join(onlyRawEndpoints, ", ") + ". " +
				"Query them with SELECT key, body_json FROM raw_latest_nonempty WHERE endpoint='<name>' and extract fields with json_extract(body_json, '$.path'). " +
				"key is the date, date range or id the request was made for. raw_latest_nonempty holds the newest non-empty response per (endpoint, key); " +
				"raw_versions keeps every version.",
			"only_raw":          onlyRawEndpoints,
			"endpoints_present": have,
		},
	}, nil
}
