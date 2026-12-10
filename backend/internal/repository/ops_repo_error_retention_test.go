//go:build unit

package repository

import (
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestOpsZeroRetentionReportsInterruptedSnapshot(t *testing.T) {
	db, mock := newSQLMock(t)
	boot := time.Now().UTC().Add(-time.Hour)
	lastTime := boot.Add(time.Minute)
	mock.ExpectQuery("SELECT COALESCE").WillReturnRows(sqlmock.NewRows([]string{"max", "snapshot", "boot"}).AddRow(9, "40:50:", boot))
	result := []string{"affected", "created_at", "id", "boot"}
	mock.ExpectQuery("WITH victims").WithArgs("-infinity", int64(0), 1, int64(9), "40:50:", boot).
		WillReturnRows(sqlmock.NewRows(result).AddRow(1, lastTime, 4, boot))
	mock.ExpectQuery("WITH victims").WithArgs(lastTime, int64(4), 1, int64(9), "40:50:", boot).
		WillReturnRows(sqlmock.NewRows(result).AddRow(0, nil, nil, boot.Add(time.Hour)))
	n, err := (&opsRepository{db: db}).CleanupErrorLogs(t.Context(), time.Time{}, 1)
	require.ErrorContains(t, err, "snapshot expired")
	require.EqualValues(t, 1, n)
	require.NoError(t, mock.ExpectationsWereMet())
}
