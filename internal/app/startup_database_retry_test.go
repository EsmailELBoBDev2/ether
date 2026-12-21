package app

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/braedonsaunders/ether/internal/admin"
	"github.com/braedonsaunders/ether/internal/config"
	"github.com/braedonsaunders/ether/internal/logredact"
	"github.com/braedonsaunders/ether/internal/startup"
)

func TestDatabaseOpenRetryReporting(t *testing.T) {
	starting := &pgconn.PgError{Code: "57P03", Message: "the database system is starting up"}
	for _, tc := range []struct {
		name  string
		err   error
		level string
		text  string
	}{
		{"starting", errors.Join(starting), "WARN", "PostgreSQL is still starting"},
		{"refused", syscall.ECONNREFUSED, "ERROR", "PostgreSQL is unreachable"},
		{"mixed", errors.Join(starting, syscall.ECONNREFUSED), "ERROR", "PostgreSQL is unreachable"},
		{"shutting down", &pgconn.PgError{Code: "57P03", Message: "the database system is shutting down"}, "ERROR", "PostgreSQL is unreachable"},
		{"untyped", errors.New(starting.Message), "ERROR", "PostgreSQL is unreachable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := admin.NewLogBuffer(4)
			now := time.Now().UTC()
			a := &App{log: slog.New(logredact.Handler(logs.Handler())), tracker: startup.NewTracker("test", func() time.Time { return now })}
			const secret = "database-test-secret"
			db := config.Database{URL: "postgres://ether:" + secret + "@database.example/ether"}
			const attempt, wait = 2, 4 * time.Second
			a.reportDatabaseOpenRetry(db, attempt, wait, fmt.Errorf("connect to %s: %w", db.URL, tc.err))

			entries := logs.Entries(4, "", "")
			if len(entries) != 1 || entries[0].Level != tc.level || !strings.Contains(entries[0].Message, tc.text) {
				t.Fatalf("retry log = %+v, want %s with %q", entries, tc.level, tc.text)
			}
			attrs := entries[0].Attrs
			if attrs["attempt"] != "2" || attrs["retry"] != "4s" || !strings.Contains(attrs["err"], tc.err.Error()) || attrs["url"] == "" {
				t.Fatalf("retry log lost diagnostics: %+v", attrs)
			}
			if strings.Contains(attrs["url"], secret) || strings.Contains(attrs["err"], secret) {
				t.Fatal("retry log exposed the database password")
			}
			status := a.tracker.Snapshot()
			if status.Phase != startup.PhaseWaitingDatabase || status.Attempt != attempt || status.RetryAt == nil || !status.RetryAt.Equal(now.Add(wait)) {
				t.Fatalf("retry status = %+v", status)
			}
		})
	}
}
