//go:build unit

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func batchImageBillingFixture(t *testing.T) *usageBillingRepository {
	t.Helper()
	db, _ := supplementBillingDB(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `CREATE TABLE users(id BIGINT PRIMARY KEY, balance NUMERIC(20,8), frozen_balance NUMERIC(20,8), updated_at TIMESTAMPTZ, deleted_at TIMESTAMPTZ);
CREATE TABLE welfare_programs(id BIGINT PRIMARY KEY, enabled BOOLEAN, launch_at TIMESTAMPTZ);
CREATE TABLE welfare_wallets(user_id BIGINT PRIMARY KEY,eligible_spend NUMERIC(20,8),wallet_version BIGINT,updated_at TIMESTAMPTZ);
CREATE TABLE welfare_spend_events(user_id BIGINT,source_type TEXT,source_id TEXT,action TEXT,amount NUMERIC(20,8),ticket_delta BIGINT,UNIQUE(source_type,source_id,action));
INSERT INTO users(id,balance,frozen_balance) VALUES(1,100,0);
INSERT INTO welfare_programs VALUES(1,true,now()-interval '1 hour');`)
	require.NoError(t, err)
	return &usageBillingRepository{db: db}
}

type batchImageBalanceReader struct {
	service.UserRepository
	db *sql.DB
}

func (r *batchImageBalanceReader) GetByID(ctx context.Context, userID int64) (*service.User, error) {
	user := &service.User{ID: userID}
	err := r.db.QueryRowContext(ctx, "SELECT balance FROM users WHERE id=$1", userID).Scan(&user.Balance)
	return user, err
}

func TestUsageBillingBatchImageRefreshesBalanceAdmission(t *testing.T) {
	for _, action := range []string{"release", "capture"} {
		t.Run(action, func(t *testing.T) {
			repo := batchImageBillingFixture(t)
			cache, _ := newMiniRedisCache(t)
			billing := service.NewBillingCacheService(cache, &batchImageBalanceReader{db: repo.db}, nil, nil, nil, nil, &config.Config{}, nil)
			t.Cleanup(billing.Stop)
			lanes := service.NewUsageBillingLaneCombiner(repo)
			t.Cleanup(lanes.Stop)
			charges := service.ProvideUsageBillingRepository(lanes, billing)
			ctx := t.Context()
			user := &service.User{ID: 1, Balance: 100}
			require.NoError(t, cache.SetUserBalance(ctx, user.ID, 100))
			const batch = "billing-cache"
			cmd := service.BatchImageBalanceHoldCommand{BatchID: batch, UserID: user.ID, APIKeyID: 7, HoldAmount: 90}
			hold := cmd
			hold.RequestID = service.BatchImageHoldRequestID(batch)
			_, err := charges.ReserveBatchImageBalance(ctx, &hold)
			require.NoError(t, err)
			// The API key now sees a positive $10, but a $20 fixed charge must fail.
			_, err = billing.ReserveFixedCharge(ctx, user, nil, nil, nil, 20)
			require.ErrorIs(t, err, service.ErrInsufficientBalance)
			require.NoError(t, cache.SetUserBalance(ctx, user.ID, 10))
			want := 100.
			if action == "release" {
				cmd.RequestID = service.BatchImageReleaseRequestID(batch)
				_, err = charges.ReleaseBatchImageBalance(ctx, &cmd)
			} else {
				cmd.RequestID = service.BatchImageCaptureRequestID(batch)
				cmd.ActualAmount = 30
				_, err = charges.CaptureBatchImageBalance(ctx, &cmd)
				want = 70
			}
			require.NoError(t, err)
			got, err := billing.GetUserBalance(ctx, user.ID)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

// Use a private schema with the same live and archived billing request keys.
// An unrelated active batch must keep its $40 frozen in every ordering.
func TestUsageBillingBatchImageTerminalOwnership(t *testing.T) {
	for _, scenario := range []string{"cancel_before_reserve", "release_after_capture", "capture_after_release", "capture_without_reserve", "archived_capture", "concurrent_terminal",
		"independent_jobs", "retry_after_rollback", "custom_capture_key", "archived_release", "concurrent_cancel_reserve"} {
		t.Run(scenario, func(t *testing.T) {
			repo := batchImageBillingFixture(t)
			db, ctx := repo.db, t.Context()
			hold := func(batch string, amount float64) error {
				_, err := repo.ReserveBatchImageBalance(ctx, &service.BatchImageBalanceHoldCommand{
					BatchID: batch, UserID: 1, APIKeyID: 7, RequestID: service.BatchImageHoldRequestID(batch), HoldAmount: amount,
				})
				return err
			}
			const batch = "target"
			capture := func() error {
				_, err := repo.CaptureBatchImageBalance(ctx, &service.BatchImageBalanceHoldCommand{
					BatchID: batch, UserID: 1, APIKeyID: 7, RequestID: service.BatchImageCaptureRequestID(batch), HoldAmount: 30, ActualAmount: 10,
				})
				return err
			}
			release := func() error {
				_, err := repo.ReleaseBatchImageBalance(ctx, &service.BatchImageBalanceHoldCommand{
					BatchID: batch, UserID: 1, APIKeyID: 7, RequestID: service.BatchImageReleaseRequestID(batch), HoldAmount: 30,
				})
				return err
			}
			require.NoError(t, hold("other", 40))
			var spent float64
			switch scenario {
			case "cancel_before_reserve":
				// Submit has inserted a visible created job. Cancellation reaches the
				// ledger before its first hold, then failed submission retries release.
				require.NoError(t, release())
				require.Error(t, hold(batch, 30))
				require.NoError(t, release())
			case "release_after_capture", "archived_capture":
				require.NoError(t, hold(batch, 30))
				require.NoError(t, capture())
				require.NoError(t, capture())
				spent = 10
				if scenario == "archived_capture" {
					_, err := db.ExecContext(ctx, `WITH moved AS (DELETE FROM usage_billing_dedup WHERE request_id=$1 RETURNING request_id,api_key_id,request_fingerprint)
INSERT INTO usage_billing_dedup_archive SELECT * FROM moved`, service.BatchImageCaptureRequestID(batch))
					require.NoError(t, err)
				}
				require.NoError(t, release())
			case "capture_after_release":
				require.NoError(t, hold(batch, 30))
				require.NoError(t, release())
				require.Error(t, capture())
			case "capture_without_reserve":
				require.Error(t, capture())
			case "retry_after_rollback":
				require.NoError(t, hold(batch, 30))
				_, err := db.ExecContext(ctx, `ALTER TABLE welfare_spend_events ADD CONSTRAINT reject_debit CHECK (amount < 0)`)
				require.NoError(t, err)
				require.Error(t, capture())
				_, err = db.ExecContext(ctx, `ALTER TABLE welfare_spend_events DROP CONSTRAINT reject_debit`)
				require.NoError(t, err)
				require.NoError(t, capture())
				require.NoError(t, capture())
				require.NoError(t, release())
				spent = 10
			case "independent_jobs":
				require.NoError(t, hold(batch, 30))
				require.NoError(t, hold("parallel", 20))
				done := make(chan error, 1)
				go func() { done <- capture() }()
				_, releaseErr := repo.ReleaseBatchImageBalance(ctx, &service.BatchImageBalanceHoldCommand{
					BatchID: "parallel", UserID: 1, APIKeyID: 7, RequestID: service.BatchImageReleaseRequestID("parallel"), HoldAmount: 20,
				})
				require.NoError(t, <-done)
				require.NoError(t, releaseErr)
				spent = 10
			case "custom_capture_key":
				require.NoError(t, hold(batch, 30))
				_, err := repo.CaptureBatchImageBalance(ctx, &service.BatchImageBalanceHoldCommand{
					BatchID: batch, UserID: 1, APIKeyID: 7, RequestID: "external-capture-key", HoldAmount: 30, ActualAmount: 10,
				})
				require.NoError(t, err)
				require.NoError(t, capture())
				require.NoError(t, release())
				spent = 10
			case "archived_release":
				require.NoError(t, hold(batch, 30))
				require.NoError(t, release())
				_, err := db.ExecContext(ctx, `WITH moved AS (DELETE FROM usage_billing_dedup WHERE request_id=$1 RETURNING request_id,api_key_id,request_fingerprint)
INSERT INTO usage_billing_dedup_archive SELECT * FROM moved`, service.BatchImageReleaseRequestID(batch))
				require.NoError(t, err)
				require.Error(t, capture())
			case "concurrent_cancel_reserve":
				done := make(chan error, 1)
				go func() { done <- hold(batch, 30) }()
				releaseErr := release()
				holdErr := <-done
				require.NoError(t, releaseErr)
				if holdErr != nil {
					require.ErrorContains(t, holdErr, "already released")
				}
				require.NoError(t, release())
			case "concurrent_terminal":
				require.NoError(t, hold(batch, 30))
				done := make(chan error, 1)
				go func() { done <- capture() }()
				releaseErr := release()
				captureErr := <-done
				require.NoError(t, releaseErr)
				if captureErr == nil {
					spent = 10
				} else {
					require.ErrorContains(t, captureErr, "already released")
				}
			}
			var balance, frozen, eligible float64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT balance,frozen_balance,COALESCE((SELECT eligible_spend FROM welfare_wallets WHERE user_id=1),0) FROM users WHERE id=1`).Scan(&balance, &frozen, &eligible))
			require.Equal(t, 40., frozen)
			require.Equal(t, 60.-spent, balance)
			require.Equal(t, spent, eligible)
		})
	}
}

// Simulate Cancel reading the created snapshot just before the submitter
// obtains the row lock and advances the job. Transitions and money are real PG.
type batchImageStaleOwnerSnapshot struct{ service.BatchImageRepository }

func (batchImageStaleOwnerSnapshot) GetBatchImageJobByBatchIDForOwner(_ context.Context, userID, keyID int64, batchID string) (*service.BatchImageJob, error) {
	return &service.BatchImageJob{BatchID: batchID, UserID: userID, APIKeyID: &keyID, Status: service.BatchImageJobStatusCreated, EstimatedCost: 30}, nil
}

func TestUsageBillingBatchImageCancelMustStillBeUnsubmitted(t *testing.T) {
	for _, current := range []string{service.BatchImageJobStatusCreated, service.BatchImageJobStatusUploading, service.BatchImageJobStatusSubmitted, service.BatchImageJobStatusRunning} {
		t.Run(current, func(t *testing.T) {
			repo := batchImageBillingFixture(t)
			ctx := t.Context()
			_, err := repo.db.ExecContext(ctx, `CREATE TABLE batch_image_jobs(batch_id TEXT PRIMARY KEY, status TEXT NOT NULL, version BIGINT DEFAULT 0, updated_at TIMESTAMPTZ,
last_error_code TEXT, last_error_message TEXT, submitted_at TIMESTAMPTZ, started_at TIMESTAMPTZ, finished_at TIMESTAMPTZ, settled_at TIMESTAMPTZ, output_deleted_at TIMESTAMPTZ);
CREATE TABLE batch_image_events(job_id TEXT,event_type TEXT,payload JSONB);`)
			require.NoError(t, err)
			const batch = "stale-snapshot"
			_, err = repo.db.ExecContext(ctx, "INSERT INTO batch_image_jobs(batch_id,status) VALUES ($1,$2)", batch, current)
			require.NoError(t, err)
			_, err = repo.ReserveBatchImageBalance(ctx, &service.BatchImageBalanceHoldCommand{BatchID: batch, UserID: 1, APIKeyID: 7, HoldAmount: 30, RequestID: service.BatchImageHoldRequestID(batch)})
			require.NoError(t, err)
			jobs := batchImageStaleOwnerSnapshot{NewBatchImageRepository(repo.db)}
			public := &service.BatchImagePublicService{Repo: jobs, BillingRepo: repo}
			_, err = public.Cancel(ctx, service.BatchImageOwner{UserID: 1, APIKeyID: 7}, batch)
			wantStatus, wantFrozen := current, 30.
			if current == service.BatchImageJobStatusCreated {
				require.NoError(t, err)
				wantStatus, wantFrozen = service.BatchImageJobStatusCancelled, 0
				require.ErrorIs(t, jobs.TransitionBatchImageJobStatus(ctx, batch, service.BatchImageJobStatusUploading, service.BatchImageTransitionOptions{}), service.ErrBatchImageInvalidTransition)
			} else {
				require.ErrorIs(t, err, service.ErrBatchImageInvalidTransition)
			}
			var status string
			var balance, frozen float64
			require.NoError(t, repo.db.QueryRowContext(ctx, `SELECT j.status,u.balance,u.frozen_balance FROM batch_image_jobs j CROSS JOIN users u WHERE j.batch_id=$1 AND u.id=1`, batch).Scan(&status, &balance, &frozen))
			require.Equal(t, wantStatus, status)
			require.Equal(t, wantFrozen, frozen)
			require.Equal(t, 100-wantFrozen, balance)
		})
	}
}
