package qqreply

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestReplyTemplateRevisionsConflictRollbackAndConfigIndependence(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	initial, err := s.GetReplyTemplates(ctx)
	if err != nil || initial.Revision != 0 || len(initial.Overrides) != 0 {
		t.Fatalf("initial: %+v %v", initial, err)
	}
	one, err := s.SaveReplyTemplates(ctx, 0, map[string]string{"iq.ack": "您好\r\n{{group_title}}"}, 42)
	if err != nil || one.Revision != 1 || one.Overrides["iq.ack"] != "您好\n{{group_title}}" {
		t.Fatalf("save: %+v %v", one, err)
	}
	if _, err = s.SaveReplyTemplates(ctx, 0, map[string]string{}, 43); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
	if _, err = s.SaveReplyTemplates(ctx, 1, map[string]string{"iq.caption": "{{unknown}}"}, 43); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad save: %v", err)
	}
	two, err := s.SaveReplyTemplates(ctx, 1, map[string]string{}, 43)
	if err != nil || two.Revision != 2 {
		t.Fatal(err)
	}
	three, err := s.RollbackReplyTemplates(ctx, 2, 1, 44)
	if err != nil || three.Revision != 3 || three.Overrides["iq.ack"] != one.Overrides["iq.ack"] {
		t.Fatalf("rollback: %+v %v", three, err)
	}
	if _, err = s.RollbackReplyTemplates(ctx, 3, 99, 44); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing revision: %v", err)
	}
	history, err := s.ListReplyTemplateRevisions(ctx)
	if err != nil || len(history) != 3 || history[0].ActorID != 44 || history[0].RestoredFromRevision == nil || *history[0].RestoredFromRevision != 1 {
		t.Fatalf("history: %+v %v", history, err)
	}
	old, err := s.GetReplyTemplateRevision(ctx, 1)
	if err != nil || old.Overrides["iq.ack"] != one.Overrides["iq.ack"] {
		t.Fatal("prior revision mutated")
	}
	if _, err = s.db.Exec(`UPDATE qq_reply_template_revisions SET actor_id=99 WHERE revision=1`); err == nil {
		t.Fatal("immutable revision allowed update")
	}
}

func TestReplyTemplateConcurrentSaveHasOneWinner(t *testing.T) {
	s := testStore(t)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.SaveReplyTemplates(context.Background(), 0, map[string]string{}, 42)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	winners, conflicts := 0, 0
	for err := range results {
		if err == nil {
			winners++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("winners=%d conflicts=%d", winners, conflicts)
	}
}

func TestReplyTemplateWritesIndependentOfBusinessLockAndHistoryBound(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(716709231248)`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err = s.SaveReplyTemplates(short, 0, map[string]string{}, 42); err != nil {
		t.Fatalf("templates blocked by business lock: %v", err)
	}
	for revision := int64(1); revision < 52; revision++ {
		if _, err = s.SaveReplyTemplates(ctx, revision, map[string]string{}, 42); err != nil {
			t.Fatal(err)
		}
	}
	history, err := s.ListReplyTemplateRevisions(ctx)
	if err != nil || len(history) != 50 || history[0].Revision != 52 || history[49].Revision != 3 {
		t.Fatalf("history bound: %+v %v", history, err)
	}
}

func TestReplyTemplatePostgresOptionalFieldsPublishedAndRollback(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	// Preserve existing administrator text and old-format templates without
	// rewriting defaults or any stored revision when editing a different field.
	legacy := "原有欢迎语\n{{group_title}}\n截图时间：{{captured_at}}（{{timezone}}）\n{{query_rules}}{{schedule_rules}}"
	first, err := s.SaveReplyTemplates(ctx, 0, map[string]string{"iq.ack": "原有欢迎语", "iq.caption": legacy}, 42)
	if err != nil {
		t.Fatal(err)
	}
	custom := map[string]string{"iq.ack": "原有欢迎语"}
	for _, def := range ReplyTemplateCatalog() {
		if def.Key != "iq.ack" {
			custom[def.Key] = "糖果小站：自定义回复。"
		}
	}
	custom["iq.caption"] = "{{group_title}}：{{captured_at}}\n{{group_title}}"
	second, err := s.SaveReplyTemplates(ctx, first.Revision, custom, 43)
	if err != nil || second.Revision != 2 {
		t.Fatalf("free text save: %+v %v", second, err)
	}
	loaded, err := s.GetReplyTemplates(ctx)
	if err != nil || loaded.Overrides["iq.ack"] != "原有欢迎语" || loaded.Overrides["iq.caption"] != custom["iq.caption"] {
		t.Fatalf("optional template read: %+v %v", loaded, err)
	}
	published := loaded.Published()
	if len(published.Templates) != 6 || published.Revision != 2 {
		t.Fatalf("published shape: %+v", published)
	}
	for key, text := range custom {
		if published.Templates[key] != text {
			t.Fatalf("published text unexpectedly replaced: %s %q", key, published.Templates[key])
		}
	}
	third, err := s.RollbackReplyTemplates(ctx, 2, 1, 44)
	if err != nil || third.Revision != 3 || third.Overrides["iq.caption"] != legacy || third.Overrides["iq.ack"] != "原有欢迎语" {
		t.Fatalf("legacy rollback: %+v %v", third, err)
	}
	fourth, err := s.RollbackReplyTemplates(ctx, 3, 2, 45)
	if err != nil || fourth.Revision != 4 || fourth.Overrides["iq.caption"] != custom["iq.caption"] {
		t.Fatalf("optional-field rollback: %+v %v", fourth, err)
	}
}

func TestRetiredTemplateKeysFilteredWithoutRewritingOldRevision(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	const original = `{"common.menu":"旧菜单：{{image_commands}} {{usage_rules}}","iq.ack":"特制回复","binding.request":"历史绑定文案","order.accepted":"历史订单文案"}`
	mustExec(t, s, `INSERT INTO qq_reply_template_revisions(revision,overrides,actor_id) VALUES(1,$1,7)`, original)
	mustExec(t, s, `UPDATE qq_reply_template_state SET active_revision=1 WHERE id=1`)
	snap, err := s.GetReplyTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Catalog) != 6 || len(snap.Overrides) != 1 || snap.Overrides["iq.ack"] != "特制回复" {
		t.Fatalf("snapshot: %+v", snap)
	}
	published := snap.Published()
	if len(published.Templates) != 6 || published.SchemaVersion != 1 || published.CatalogVersion != 1 || published.Templates["common.menu"] != snap.Catalog[0].DefaultText {
		t.Fatalf("CF projection: %+v", published)
	}
	prior, err := s.GetReplyTemplateRevision(ctx, 1)
	if err != nil || len(prior.Overrides) != 1 {
		t.Fatalf("prior: %+v %v", prior, err)
	}
	restored, err := s.RollbackReplyTemplates(ctx, 1, 1, 8)
	if err != nil || len(restored.Overrides) != 1 || restored.Overrides["iq.ack"] != "特制回复" {
		t.Fatalf("restored: %+v %v", restored, err)
	}
	var preserved bool
	if err = s.db.QueryRow(`SELECT overrides=$1::jsonb FROM qq_reply_template_revisions WHERE revision=1`, original).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("history changed %v", err)
	}
	if _, err = s.SaveReplyTemplates(ctx, 2, map[string]string{"binding.request": "retired"}, 9); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}
