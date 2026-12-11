package repository

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

type moderationSettingsAfterRead struct {
	*settingRepository
	afterRead func()
}

func (r *moderationSettingsAfterRead) GetValue(ctx context.Context, key string) (string, error) {
	value, err := r.settingRepository.GetValue(ctx, key)
	r.afterRead()
	return value, err
}

func TestModerationExclusionsSurviveLegacyConfigReplacement(t *testing.T) {
	ctx := t.Context()
	db := upstreamAC1B8F1TestDatabase(t, ctx)
	baseline := fstest.MapFS{}
	files, err := fs.Glob(migrations.FS, "*.sql")
	require.NoError(t, err)
	for _, name := range files {
		if name >= "280" {
			continue
		}
		data, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		baseline[name] = &fstest.MapFile{Data: data}
	}
	require.NoError(t, applyMigrationsFS(ctx, db, baseline))
	const key = "content_moderation_config"
	const replace = `INSERT INTO settings(key,value) VALUES($1,$2)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`
	const protected = `{"mode":"pre_block","excluded_account_ids":[101,202]}`
	const legacy = `{"mode":"observe"}`
	_, err = db.ExecContext(ctx, replace, key, protected)
	require.NoError(t, err)
	before := upstreamAC1B8F1History(t, ctx, db)
	require.NoError(t, applyMigrationsFS(ctx, db, migrations.FS))
	after := upstreamAC1B8F1History(t, ctx, db)
	for name, row := range before {
		require.Equal(t, row, after[name])
	}
	require.NoError(t, applyMigrationsFS(ctx, db, migrations.FS))
	require.Equal(t, after, upstreamAC1B8F1History(t, ctx, db))

	_, err = db.ExecContext(ctx, replace, key, legacy)
	require.ErrorContains(t, err, "excluded_account_ids")
	var value string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=$1", key).Scan(&value))
	require.JSONEq(t, protected, value)
	// A capable writer may replace or explicitly clear the list.
	for _, config := range []string{`{"excluded_account_ids":[7]}`, `{"excluded_account_ids":[]}`, legacy} {
		_, err = db.ExecContext(ctx, replace, key, config)
		require.NoError(t, err)
	}
	for _, value := range []string{protected, "arbitrary text"} {
		_, err = db.ExecContext(ctx, replace, "unrelated", value)
		require.NoError(t, err)
	}

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	settings := &settingRepository{client: client}
	writer := service.NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil)
	defer writer.Stop()
	for _, scenario := range []string{"absent", "empty string", "persisted empty list"} {
		t.Run(scenario, func(t *testing.T) {
			_, err := db.ExecContext(ctx, "DELETE FROM settings WHERE key=$1", key)
			require.NoError(t, err)
			if scenario != "absent" {
				initial := ""
				if scenario == "persisted empty list" {
					initial = `{"excluded_account_ids":[]}`
				}
				_, err = db.ExecContext(ctx, replace, key, initial)
				require.NoError(t, err)
			}
			// Another writer saves the first exclusions after this service reads
			// the old setting and before it writes an unrelated mode change.
			interleaved := &moderationSettingsAfterRead{settings, func() {
				_, err := db.ExecContext(ctx, replace, key, protected)
				require.NoError(t, err)
			}}
			svc := service.NewContentModerationService(interleaved, nil, nil, nil, nil, nil, nil, nil)
			defer svc.Stop()
			mode := service.ContentModerationModeObserve
			_, err = svc.UpdateConfig(ctx, service.UpdateContentModerationConfigInput{Mode: &mode})
			require.Equal(t, 409, infraerrors.Code(err))
			got, err := settings.GetValue(ctx, key)
			require.NoError(t, err)
			require.JSONEq(t, protected, got)
			empty := []int64{}
			_, err = writer.UpdateConfig(ctx, service.UpdateContentModerationConfigInput{ExcludedAccountIDs: &empty})
			require.NoError(t, err)
			var ids string
			require.NoError(t, db.QueryRowContext(ctx, "SELECT value::jsonb->>'excluded_account_ids' FROM settings WHERE key=$1", key).Scan(&ids))
			require.JSONEq(t, "[]", ids)
		})
	}
	// Both a missing setting and an existing blank value are legitimate first saves.
	_, err = db.ExecContext(ctx, "DELETE FROM settings WHERE key=$1", key)
	require.NoError(t, err)
	_, err = writer.UpdateConfig(ctx, service.UpdateContentModerationConfigInput{})
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, replace, key, "")
	require.NoError(t, err)
	_, err = writer.UpdateConfig(ctx, service.UpdateContentModerationConfigInput{})
	require.NoError(t, err)
}
