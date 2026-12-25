package agents

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/qiq-mine/coordinator/internal/store"
)

func TestSessionStore_AppendAndRecentOrder(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.MigrateSessions(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ss := NewSessionStore(db)
	ctx := context.Background()
	if err := ss.Append(ctx, "s1", "user", "第一句"); err != nil {
		t.Fatal(err)
	}
	if err := ss.Append(ctx, "s1", "assistant", "第二句"); err != nil {
		t.Fatal(err)
	}
	if err := ss.Append(ctx, "s2", "user", "另一会话"); err != nil {
		t.Fatal(err)
	}
	got, err := ss.Recent(ctx, "s1", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Content != "第一句" || got[1].Content != "第二句" {
		t.Fatalf("unexpected history: %+v", got)
	}
}
