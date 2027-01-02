package tenantstats

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Counting reads every row of a table, so it gets longer than the other statements.
const countTimeout = 2 * time.Minute

// Table is one of the app's tables with tenants' data in it.
type Table struct {
	Name string // Like customers.

	// Tenants is a query that returns the tenant of every row. It's only needed for a table without a
	// tenant column, such as
	// "SELECT c.tenant FROM customer_emails e JOIN customers c ON c.id = e.customer_id".
	Tenants string
}

// Stored is how much a tenant has stored.
type Stored struct {
	Rows  int64 `json:"rows"`
	Bytes int64 `json:"bytes"`
}

// Size is the bytes in a readable unit, like 61 MB.
func (s Stored) Size() string {
	const unit = 1024
	size, units := float64(s.Bytes), []string{"B", "KB", "MB", "GB", "TB"}
	for size >= unit && len(units) > 1 {
		size, units = size/unit, units[1:]
	}
	if size < 10 && units[0] != "B" {
		return fmt.Sprintf("%.1f %s", size, units[0])
	}
	return fmt.Sprintf("%.0f %s", size, units[0])
}

// StartStorage counts what each tenant has stored in the tables, once a day until the process exits.
// onError gets any error, for logging.
func StartStorage(db *sql.DB, tables []Table, onError func(error)) {
	go func() {
		for {
			if err := countIfDue(db, tables); err != nil {
				onError(err)
			}
			time.Sleep(time.Hour)
		}
	}()
}

// countIfDue checks when it was last counted, so a restart doesn't count everything again.
func countIfDue(db *sql.DB, tables []Table) error {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()
	var due bool
	err := db.QueryRowContext(ctx, `
	SELECT COALESCE(MAX(counted_at) < NOW() - INTERVAL '1 day', TRUE) FROM tenant_storage`).Scan(&due)
	if err != nil {
		return fmt.Errorf("checking when storage was counted: %w", err)
	}
	if !due {
		return nil
	}
	return CountStorage(context.Background(), db, tables)
}

// CountStorage counts what each tenant has stored in the tables now, and saves it for this month. If one
// table fails, it still counts the others.
func CountStorage(ctx context.Context, db *sql.DB, tables []Table) error {
	month := time.Now().In(zone).Format("2006-01") + "-01"
	var problems []error
	for _, table := range tables {
		if err := countTable(ctx, db, table, month); err != nil {
			problems = append(problems, fmt.Errorf("counting %s: %w", table.Name, err))
		}
	}
	return errors.Join(problems...)
}

func countTable(ctx context.Context, db *sql.DB, table Table, month string) error {
	ctx, cancel := context.WithTimeout(ctx, countTimeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// So a tenant that doesn't have anything there anymore isn't left with an old count.
	if _, err := tx.ExecContext(ctx, `
	DELETE FROM tenant_storage WHERE month = $1::text::date AND table_name = $2`, month, table.Name); err != nil {
		return err
	}
	tenants := table.Tenants
	if tenants == "" {
		tenants = "SELECT tenant FROM " + table.Name
	}
	// The size includes indexes. It's split by rows because measuring each one would read the whole table.
	if _, err := tx.ExecContext(ctx, `
	INSERT INTO tenant_storage (month, tenant, table_name, row_count, bytes)
	SELECT $1::text::date, tenant, $2::text, COUNT(*),
		pg_total_relation_size($2::text::regclass)::numeric * COUNT(*) / SUM(COUNT(*)) OVER ()
	FROM (`+tenants+`) AS stored (tenant)
	WHERE tenant IS NOT NULL
	GROUP BY tenant
	ON CONFLICT (month, tenant, table_name) DO UPDATE
	SET row_count = EXCLUDED.row_count, bytes = EXCLUDED.bytes, counted_at = EXCLUDED.counted_at`, month, table.Name); err != nil {
		return err
	}
	return tx.Commit()
}

// addStorage adds what the report's tenants had stored at the last count of the month.
func addStorage(ctx context.Context, db *sql.DB, start time.Time, tenants map[string]*TenantReport) error {
	rows, err := db.QueryContext(ctx, `
	SELECT tenant, table_name, row_count, bytes
	FROM tenant_storage
	WHERE month = $1::text::date`, formatDay(start))
	if err != nil {
		return fmt.Errorf("getting storage: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, table string
		var stored Stored
		if err := rows.Scan(&name, &table, &stored.Rows, &stored.Bytes); err != nil {
			return fmt.Errorf("reading storage: %w", err)
		}
		t := tenants[name]
		if t == nil {
			continue // They uninstalled before this month.
		}
		if t.Storage == nil {
			t.Storage = make(map[string]Stored)
		}
		t.Storage[table] = stored
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading storage: %w", err)
	}
	return nil
}
