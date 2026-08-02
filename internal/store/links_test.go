package store

import (
	"testing"

	"github.com/yan5xu/memex/internal/domain"
)

func TestRefreshBodyNoOpPreservesLinksAndOperationLog(t *testing.T) {
	s, err := Init(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.CreateType("note"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddField("note", "title", domain.FieldText, false, false, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateObject("note", "note.target", "Target", nil); err != nil {
		t.Fatal(err)
	}
	body := "# Source\n\nMentions [[note.target]].\n"
	if _, err := s.CreateObjectWithBody("note", "note.source", "Source", nil, &body); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshBody("note.source"); err != nil {
		t.Fatal(err)
	}

	beforeLinks, err := s.Links("note.source")
	if err != nil {
		t.Fatal(err)
	}
	beforeOps := operationCount(t, s)
	var beforeUpdatedAt string
	if err := s.DB.QueryRow(`SELECT updated_at FROM objects WHERE id = ?`, "note.source").Scan(&beforeUpdatedAt); err != nil {
		t.Fatal(err)
	}

	if err := s.RefreshBody("note.source"); err != nil {
		t.Fatal(err)
	}

	afterLinks, err := s.Links("note.source")
	if err != nil {
		t.Fatal(err)
	}
	afterOps := operationCount(t, s)
	var afterUpdatedAt string
	if err := s.DB.QueryRow(`SELECT updated_at FROM objects WHERE id = ?`, "note.source").Scan(&afterUpdatedAt); err != nil {
		t.Fatal(err)
	}

	if len(beforeLinks) != 1 || len(afterLinks) != 1 || beforeLinks[0].ID != afterLinks[0].ID {
		t.Fatalf("expected no-op refresh to preserve body link identity, before=%#v after=%#v", beforeLinks, afterLinks)
	}
	if afterOps != beforeOps {
		t.Fatalf("expected no-op refresh not to append an operation, before=%d after=%d", beforeOps, afterOps)
	}
	if afterUpdatedAt != beforeUpdatedAt {
		t.Fatalf("expected no-op refresh to preserve updated_at, before=%q after=%q", beforeUpdatedAt, afterUpdatedAt)
	}
}

func TestRefreshBodyUpdatesLinkResolutionWithoutBodyChange(t *testing.T) {
	s, err := Init(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.CreateType("note"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddField("note", "title", domain.FieldText, false, false, nil, ""); err != nil {
		t.Fatal(err)
	}
	body := "# Source\n\nMentions [[note.target]].\n"
	if _, err := s.CreateObjectWithBody("note", "note.source", "Source", nil, &body); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshBody("note.source"); err != nil {
		t.Fatal(err)
	}
	beforeLinks, err := s.Links("note.source")
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeLinks) != 1 || beforeLinks[0].Resolved {
		t.Fatalf("expected unresolved link before target creation, got %#v", beforeLinks)
	}
	beforeOps := operationCount(t, s)

	if _, err := s.CreateObject("note", "note.target", "Target", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshBody("note.source"); err != nil {
		t.Fatal(err)
	}
	afterLinks, err := s.Links("note.source")
	if err != nil {
		t.Fatal(err)
	}
	if len(afterLinks) != 1 || !afterLinks[0].Resolved {
		t.Fatalf("expected refresh to resolve link after target creation, got %#v", afterLinks)
	}
	if operationCount(t, s) != beforeOps+2 {
		t.Fatal("expected target creation and changed refresh to be recorded")
	}
}

func TestSetValueTxResolvesFieldLinksWithinTransaction(t *testing.T) {
	s, err := Init(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.CreateType("note"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddField("note", "related", domain.FieldRefList, false, false, nil, "note"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateObject("note", "note.target", "Target", nil); err != nil {
		t.Fatal(err)
	}
	fd, err := s.GetField("note", "related")
	if err != nil {
		t.Fatal(err)
	}

	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO objects(id, type_id, title, body_path) VALUES(?, ?, ?, ?)`,
		"note.source", "note", "Source", "bodies/note.source.md"); err != nil {
		t.Fatal(err)
	}
	if err := s.setValueTx(tx, "note.source", fd, []string{"note.target", "note.source", "note.missing"}); err != nil {
		t.Fatal(err)
	}

	rows, err := tx.Query(`SELECT to_object_id, resolved FROM links WHERE from_object_id = ?`, "note.source")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	resolvedByTarget := make(map[string]bool)
	for rows.Next() {
		var target string
		var resolved bool
		if err := rows.Scan(&target, &resolved); err != nil {
			t.Fatal(err)
		}
		resolvedByTarget[target] = resolved
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !resolvedByTarget["note.target"] {
		t.Fatal("existing target is unresolved")
	}
	if !resolvedByTarget["note.source"] {
		t.Fatal("self-reference is unresolved inside transaction")
	}
	missingResolved, exists := resolvedByTarget["note.missing"]
	if !exists {
		t.Fatal("missing target link was not created")
	}
	if missingResolved {
		t.Fatal("missing target is resolved")
	}
}

func operationCount(t *testing.T, s *Store) int {
	t.Helper()
	var count int
	if err := s.DB.QueryRow(`SELECT count(*) FROM ops`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
