package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigrateSessions_Idempotent(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "adk_sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := MigrateSessions(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if err := MigrateSessions(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name='chat_messages'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("chat_messages table missing")
	}
}
