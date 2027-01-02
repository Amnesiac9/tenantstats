package tenantstats

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"
	"time"
)

// storedRows returns this month's row counts, like "customers big 90".
func storedRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`
	SELECT table_name || ' ' || tenant || ' ' || row_count FROM tenant_storage ORDER BY table_name, row_count DESC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestStorage(t *testing.T) {
	db := testDB(t)
	for _, statement := range []string{
		"CREATE TEMP TABLE customers (id INT PRIMARY KEY, tenant TEXT)",
		"CREATE TEMP TABLE customer_emails (customer_id INT, email TEXT)",
		"CREATE TEMP TABLE empty_table (tenant TEXT)",
		"INSERT INTO customers SELECT n, CASE WHEN n <= 900 THEN 'big' ELSE 'small' END FROM generate_series(1, 1000) n",
		"INSERT INTO customers VALUES (1001, 'gone'), (1002, NULL)",
		"INSERT INTO customer_emails SELECT id, 'someone@example.com' FROM customers WHERE tenant = 'big'",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, tenant := range []string{"big", "small", "nothing-stored"} {
		addInstall(t, db, tenant, "2024-05-01 12:00", "")
	}
	addInstall(t, db, "gone", "2024-05-01 12:00", "2024-06-01 12:00")

	tables := []Table{
		{Name: "customers"},
		{Name: "customer_emails", Tenants: "SELECT c.tenant FROM customer_emails e JOIN customers c ON c.id = e.customer_id"},
		{Name: "empty_table"},
	}
	if err := countIfDue(db, tables); err != nil {
		t.Fatal(err)
	}
	if got, want := storedRows(t, db), []string{"customer_emails big 900", "customers big 900", "customers small 100", "customers gone 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q want %q", got, want)
	}

	var size, total int64
	err := db.QueryRow("SELECT pg_total_relation_size('customers'), SUM(bytes) FROM tenant_storage WHERE table_name = 'customers'").Scan(&size, &total)
	if err != nil {
		t.Fatal(err)
	}
	if size == 0 || total < size-3 || total > size+3 { // Each tenant's share is rounded.
		t.Errorf("the tenants' sizes add up to %d, want the table's %d", total, size)
	}

	report, err := MonthReport(t.Context(), db, time.Now().In(zone).Format("2006-01"))
	if err != nil {
		t.Fatal(err)
	}
	stored := make(map[string]int64)
	for _, tenant := range report.Tenants {
		stored[tenant.Tenant] = tenant.Stored().Rows
	}
	if want := map[string]int64{"big": 1800, "small": 100, "nothing-stored": 0}; !reflect.DeepEqual(stored, want) {
		t.Errorf("rows in the report: got %v want %v", stored, want)
	}
	var out strings.Builder
	if err := report.Write(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "RECORDS   STORED") || !strings.Contains(out.String(), "1800") {
		t.Errorf("the table is missing the storage:\n%s", out.String())
	}

	// It's only counted once a day.
	if _, err := db.Exec("DELETE FROM customers WHERE tenant = 'small'"); err != nil {
		t.Fatal(err)
	}
	if err := countIfDue(db, tables); err != nil {
		t.Fatal(err)
	}
	if got := storedRows(t, db); len(got) != 4 {
		t.Errorf("counted again on the same day: got %q", got)
	}

	// A day later it starts over, and a table that fails doesn't stop the rest.
	if _, err := db.Exec("UPDATE tenant_storage SET counted_at = counted_at - INTERVAL '25 hours'"); err != nil {
		t.Fatal(err)
	}
	err = countIfDue(db, append([]Table{{Name: "missing_table"}}, tables...))
	if err == nil || !strings.Contains(err.Error(), "counting missing_table") {
		t.Errorf("got error %v, want one for missing_table", err)
	}
	if got, want := storedRows(t, db), []string{"customer_emails big 900", "customers big 900", "customers gone 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the next day: got %q want %q", got, want)
	}
}

func TestSize(t *testing.T) {
	for bytes, want := range map[int64]string{
		0: "0 B", 1023: "1023 B", 1536: "1.5 KB", 64 << 20: "64 MB", 1288490189: "1.2 GB", 5000 << 40: "5000 TB",
	} {
		if got := (Stored{Bytes: bytes}).Size(); got != want {
			t.Errorf("%d: got %s want %s", bytes, got, want)
		}
	}
}

// A database from v0.1 gets the same tables, and events for the installs it already had.
func TestUpgrade(t *testing.T) {
	db := testDB(t)
	addInstall(t, db, "winery", "2026-01-05 12:00", "2026-01-07 12:00")
	addInstall(t, db, "winery", "2026-02-01 12:00", "")
	if _, err := db.Exec("DROP TABLE tenant_events, tenant_storage"); err != nil {
		t.Fatal(err)
	}

	migrate(t, db, "upgrade_v0.2.sql")
	if got := events(t, db, "winery"); got != "install, uninstall, install" {
		t.Errorf("events: got %s", got)
	}
	if err := RecordUninstall(db, "winery"); err != nil {
		t.Fatal(err)
	}
	if got := events(t, db, "winery"); got != "install, uninstall, install, uninstall" {
		t.Errorf("events after an uninstall: got %s", got)
	}
}
