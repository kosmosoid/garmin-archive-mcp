package mcpserver

import (
	"strings"
	"testing"
	"time"
)

func sqlRows(t *testing.T, q string) (obj, string) {
	t.Helper()
	return call(t, newClient(t), "sql", obj{"query": q})
}

func TestSQL_SelectWorks(t *testing.T) {
	out, errText := sqlRows(t, "SELECT 1 AS a, 'x' AS b; -- trailing")
	if errText != "" {
		t.Fatal(errText)
	}
	cols := out["columns"].([]any)
	rows := out["rows"].([]any)
	if len(cols) != 2 || cols[0] != "a" || len(rows) != 1 || out["truncated"] != false {
		t.Fatalf("unexpected result: %v", out)
	}
	if r := rows[0].([]any); r[0].(float64) != 1 || r[1] != "x" {
		t.Fatalf("row = %v", r)
	}
	out, errText = sqlRows(t, "WITH x AS (SELECT count(*) AS n FROM days) SELECT n FROM x")
	if errText != "" || len(out["rows"].([]any)) != 1 {
		t.Fatalf("WITH failed: %v %s", out, errText)
	}
}

func TestSQL_RejectsWrites(t *testing.T) {
	cs := newClient(t)
	count := func() float64 {
		out, errText := call(t, cs, "sql", obj{"query": "SELECT count(*) FROM days"})
		if errText != "" {
			t.Fatal(errText)
		}
		return out["rows"].([]any)[0].([]any)[0].(float64)
	}
	before := count()
	if before == 0 {
		t.Fatal("fixture days table is empty")
	}
	for _, q := range []string{
		"DELETE FROM days",
		"WITH x AS (SELECT 1) INSERT INTO meta VALUES(1,1)",
		"ATTACH 'x' AS y",
		"PRAGMA writable_schema=1",
		"SELECT 1; DROP TABLE days",
		"SELECT 1; /* c */ SELECT 2",
		"/* hide */ DELETE FROM days",
		"-- c\nDELETE FROM days",
		"SELECT 1 /* unterminated",
		"SELECT 'unterminated",
		"",
		"  ;  ",
		"VACUUM",
		"SELECT 1 WHERE 'a'='a' OR 1 IN (SELECT 1); DELETE FROM days",
	} {
		if _, errText := call(t, cs, "sql", obj{"query": q}); errText == "" {
			t.Errorf("query %q was accepted", q)
		}
	}
	if after := count(); after != before {
		t.Fatalf("days changed: %v -> %v", before, after)
	}
}

func TestSQL_KeywordInStringAllowed(t *testing.T) {
	for _, q := range []string{
		"SELECT 'delete'",
		"SELECT 'it''s; DROP TABLE days'",
		"SELECT 1 AS \"delete\"",
		"SELECT 1 AS [drop]",
		"SELECT 1 AS `insert`",
		"SELECT 1 /* DROP TABLE x; */ -- DELETE\n",
		"SELECT 1;",
	} {
		if _, errText := sqlRows(t, q); errText != "" {
			t.Errorf("query %q rejected: %s", q, errText)
		}
	}
}

func TestSQL_ReplaceFunctionAllowed(t *testing.T) {
	out, errText := sqlRows(t, "SELECT replace('abc', 'b', 'x') AS r, REPLACE ('a','a','b')")
	if errText != "" {
		t.Fatal(errText)
	}
	if r := out["rows"].([]any)[0].([]any); r[0] != "axc" {
		t.Errorf("row = %v", r)
	}
	for _, q := range []string{
		"REPLACE INTO meta VALUES('a','b')",
		"WITH x AS (SELECT 1) REPLACE INTO meta VALUES('a','b')",
		"SELECT 1; REPLACE INTO meta VALUES('a','b')",
	} {
		if _, errText := sqlRows(t, q); errText == "" {
			t.Errorf("query %q was accepted", q)
		}
	}
}

func TestSQL_OutputSizeCap(t *testing.T) {
	// 300 rows of ~2 KB each exceed the 200 KB output cap.
	out, errText := sqlRows(t, "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<300) SELECT n, hex(zeroblob(1000)) FROM r")
	if errText != "" {
		t.Fatal(errText)
	}
	n := len(out["rows"].([]any))
	if out["truncated"] != true || n >= 300 || n == 0 {
		t.Fatalf("rows=%d truncated=%v", n, out["truncated"])
	}
	if n*2000 > 200*1024 {
		t.Errorf("rows=%d exceed the byte cap", n)
	}
}

func TestSQL_DescriptionMatchesLimits(t *testing.T) {
	if !strings.Contains(sqlDesc, defaultSQLTimeout.String()) || !strings.Contains(sqlDesc, "500 rows") {
		t.Errorf("description does not state the limits: %s", sqlDesc)
	}
}

func TestSQL_RowCap(t *testing.T) {
	out, errText := sqlRows(t, "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<600) SELECT n FROM r")
	if errText != "" {
		t.Fatal(errText)
	}
	if n := len(out["rows"].([]any)); n != 500 || out["truncated"] != true {
		t.Fatalf("rows=%d truncated=%v", n, out["truncated"])
	}
	out, _ = sqlRows(t, "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r WHERE n<500) SELECT n FROM r")
	if n := len(out["rows"].([]any)); n != 500 || out["truncated"] != false {
		t.Fatalf("exact cap: rows=%d truncated=%v", n, out["truncated"])
	}
}

func TestSQL_TimeoutRecursiveCTE(t *testing.T) {
	cs := newClientTimeout(t, 500*time.Millisecond)
	start := time.Now()
	_, errText := call(t, cs, "sql", obj{"query": "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM r) SELECT count(*) FROM r"})
	if errText == "" || !strings.Contains(errText, "timed out") {
		t.Fatalf("expected timeout error, got %q", errText)
	}
	if el := time.Since(start); el > 11*time.Second {
		t.Fatalf("took %s", el)
	}
}
