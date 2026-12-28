package user

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
)

// With one connection per pool, KILL can only run after the rows are closed.
func TestKillLoginSessionsNeedsOneConnection(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck
	db.SetMaxOpenConns(1)
	mock.ExpectQuery("SELECT").WillReturnRows(sqlmock.NewRows([]string{"session_id"}).AddRow(51).AddRow(52))
	mock.ExpectExec("KILL 51").WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec("KILL 52").WillReturnResult(sqlmock.NewResult(0, 0))

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	e := external{userDB: mockDB{
		MockQuery: func(ctx context.Context, q xsql.Query) (*sql.Rows, error) { return db.QueryContext(ctx, q.String) },
		MockExec: func(ctx context.Context, q xsql.Query) error {
			_, err := db.ExecContext(ctx, q.String)
			return err
		},
	}}
	if err := e.killLoginSessions(ctx, "login"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}
