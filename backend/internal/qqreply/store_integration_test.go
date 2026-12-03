package qqreply

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("QQ_REPLY_TEMPLATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("QQ_REPLY_TEMPLATE_TEST_DATABASE_URL is required for real PostgreSQL tests")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" && parsed.Hostname() != "::1") {
		t.Fatal("only explicit loopback test PostgreSQL is allowed")
	}
	db, e := sql.Open("postgres", dsn)
	if e != nil {
		t.Fatal(e)
	}
	db.SetMaxOpenConns(20)
	schema := "qq_reply_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, e = db.Exec(`CREATE SCHEMA ` + schema); e != nil {
		t.Fatal(e)
	}
	params := parsed.Query()
	params.Set("search_path", schema)
	parsed.RawQuery = params.Encode()
	scoped, e := sql.Open("postgres", parsed.String())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if err := scoped.Close(); err != nil {
			t.Error(err)
		}
		if _, err := db.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	b, e := os.ReadFile(filepath.Join("..", "..", "migrations", "250_qq_reply_templates.sql"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = scoped.Exec(string(b)); e != nil {
		t.Fatal(e)
	}
	return NewStore(scoped)
}
func mustExec(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if _, err := s.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}
