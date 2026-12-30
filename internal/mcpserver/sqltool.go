package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	sqlRowCap         = 500
	sqlByteCap        = 200 * 1024 // serialized rows
	defaultSQLTimeout = 10 * time.Second
)

var sqlDesc = "Run a read-only SQL query against the SQLite archive. Only a single SELECT or WITH statement is accepted " +
	"(no writes, ATTACH, PRAGMA); the connection is also opened read-only. Results are capped at " + strconv.Itoa(sqlRowCap) +
	" rows and about " + strconv.Itoa(sqlByteCap/1024) + " KB of JSON (truncated=true when more exist; select fewer or narrower columns) " +
	"and the query is aborted after " + defaultSQLTimeout.String() + ". Call schema first to learn the tables and columns. " +
	"Raw API JSON is available through json_extract on the raw_latest_nonempty view " +
	"(columns endpoint, key, body_json, fetched_at), e.g. SELECT json_extract(body_json, '$.field') FROM raw_latest_nonempty WHERE endpoint='sleep'. " +
	"Returns {columns, rows, truncated}; rows are arrays aligned with columns."

type sqlInput struct {
	Query string `json:"query" jsonschema:"a single SELECT or WITH statement"`
}

var forbiddenSQLWords = map[string]bool{
	"ATTACH": true, "DETACH": true, "PRAGMA": true, "VACUUM": true, "INSERT": true, "UPDATE": true,
	"DELETE": true, "REPLACE": true, "CREATE": true, "DROP": true, "ALTER": true,
}

// checkReadOnlySQL is the first line of defence (mode=ro and query_only are the
// second): it tokenises q, skipping comments, string literals and quoted
// identifiers, then requires a single statement that starts with SELECT or
// WITH and contains no forbidden keyword.
func checkReadOnlySQL(q string) error {
	var words []string
	semis := 0
	// afterSemi is set once a statement terminator was seen; any later token is a second statement.
	afterSemi := false
	for i := 0; i < len(q); {
		c := q[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && i+1 < len(q) && q[i+1] == '-':
			for i < len(q) && q[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(q) && q[i+1] == '*':
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return errors.New("unterminated comment")
			}
			i += 2 + end + 2
		case c == '\'' || c == '"' || c == '`' || c == '[':
			closer := c
			if c == '[' {
				closer = ']'
			}
			i++
			closed := false
			for i < len(q) {
				if q[i] == closer {
					// a doubled quote is an escaped quote ([...] has no escape)
					if closer != ']' && i+1 < len(q) && q[i+1] == closer {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return errors.New("unterminated string or quoted identifier")
			}
			if afterSemi {
				return errors.New("only a single statement is allowed")
			}
		case c == ';':
			semis++
			afterSemi = true
			i++
		case isWordByte(c):
			j := i
			for j < len(q) && isWordByte(q[j]) {
				j++
			}
			if afterSemi {
				return errors.New("only a single statement is allowed")
			}
			w := strings.ToUpper(q[i:j])
			if w == "REPLACE" && nextByte(q, j) == '(' {
				w = "REPLACE(" // the replace() string function, not REPLACE INTO
			}
			words = append(words, w)
			i = j
		default:
			if afterSemi {
				return errors.New("only a single statement is allowed")
			}
			i++
		}
	}
	if len(words) == 0 {
		return errors.New("empty query")
	}
	if words[0] != "SELECT" && words[0] != "WITH" {
		return errors.New("only SELECT or WITH queries are allowed")
	}
	for _, w := range words {
		if forbiddenSQLWords[w] {
			return fmt.Errorf("keyword %s is not allowed in a read-only query", w)
		}
	}
	return nil
}

// nextByte returns the first byte at or after i that is not whitespace or
// part of a comment (0 at the end of q).
func nextByte(q string, i int) byte {
	for i < len(q) {
		switch c := q[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && i+1 < len(q) && q[i+1] == '-':
			for i < len(q) && q[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(q) && q[i+1] == '*':
			end := strings.Index(q[i+2:], "*/")
			if end < 0 {
				return 0
			}
			i += 2 + end + 2
		default:
			return c
		}
	}
	return 0
}

func isWordByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func (t *tools) sql(ctx context.Context, _ *mcp.CallToolRequest, in sqlInput) (*mcp.CallToolResult, obj, error) {
	if err := checkReadOnlySQL(in.Query); err != nil {
		return nil, nil, err
	}
	timeout := t.sqlTimeout
	if timeout <= 0 {
		timeout = defaultSQLTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rows, err := t.db.QueryContext(ctx, in.Query)
	if err != nil {
		return nil, nil, sqlError(ctx, err, timeout)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, sqlError(ctx, err, timeout)
	}
	out := [][]any{}
	truncated := false
	size := 0
	for rows.Next() {
		if len(out) >= sqlRowCap {
			truncated = true
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, sqlError(ctx, err, timeout)
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		b, err := json.Marshal(vals)
		if err != nil {
			return nil, nil, err
		}
		if size += len(b) + 1; size > sqlByteCap {
			truncated = true
			break
		}
		out = append(out, vals)
	}
	if !truncated {
		if err := rows.Err(); err != nil {
			return nil, nil, sqlError(ctx, err, timeout)
		}
	}
	return nil, obj{"columns": cols, "rows": out, "truncated": truncated}, nil
}

func sqlError(ctx context.Context, err error, timeout time.Duration) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("query timed out after %s", timeout)
	}
	return err
}
