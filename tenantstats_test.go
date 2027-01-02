package tenantstats

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// testDB returns a database with empty copies of the tables. They're temporary, so any Postgres
// works and nothing is left behind.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("DB_STRING")
	if dsn == "" {
		t.Fatal("DB_STRING is not set. The tests need a Postgres database, any one works.")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeExec // Works through PgBouncer in transaction mode.
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1) // Temporary tables belong to one connection.

	migrate(t, db, "schema.sql")
	return db
}

// migrate runs the up part of a migration, with temporary tables.
func migrate(t *testing.T, db *sql.DB, file string) {
	t.Helper()
	schema, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	up, _, _ := strings.Cut(strings.ReplaceAll(string(schema), "\r\n", "\n"), "-- +goose Down")
	for _, statement := range strings.Split(strings.ReplaceAll(up, "CREATE TABLE", "CREATE TEMP TABLE"), ";\n") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v\n%s", file, err, statement)
		}
	}
}

func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, zone)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// addInstall adds a past install. Leave to empty if it's still installed.
func addInstall(t *testing.T, db *sql.DB, tenant, from, to string) {
	t.Helper()
	var end sql.NullTime
	if to != "" {
		end = sql.NullTime{Time: at(t, to), Valid: true}
	}
	if _, err := db.Exec("INSERT INTO tenant_installs (tenant, installed_at, uninstalled_at) VALUES ($1, $2, $3)", tenant, at(t, from), end); err != nil {
		t.Fatal(err)
	}
}

// countInstalls returns how many installs the tenant has had, and how many are current.
func countInstalls(t *testing.T, db *sql.DB, tenant string) (total, current int) {
	t.Helper()
	err := db.QueryRow("SELECT COUNT(*), COUNT(*) FILTER (WHERE uninstalled_at IS NULL) FROM tenant_installs WHERE tenant = $1", tenant).Scan(&total, &current)
	if err != nil {
		t.Fatal(err)
	}
	return total, current
}

// events returns the tenant's events in order, like "install 2, uninstall".
func events(t *testing.T, db *sql.DB, tenant string) string {
	t.Helper()
	var list string
	err := db.QueryRow(`
	SELECT COALESCE(STRING_AGG(TRIM(event || ' ' || app_version), ', ' ORDER BY id), '')
	FROM tenant_events WHERE tenant = $1`, tenant).Scan(&list)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestInstallUpgradeAndUninstall(t *testing.T) {
	db := testDB(t)
	install := func(version string) func() error { return func() error { return RecordInstall(db, "winery", version) } }
	upgrade := func(version string) func() error { return func() error { return RecordUpgrade(db, "winery", version) } }
	uninstall := func() error { return RecordUninstall(db, "winery") }
	wait := func(minutes int) func() error {
		return func() error {
			_, err := db.Exec(`
			UPDATE tenant_installs SET installed_at = installed_at - $1 * INTERVAL '1 minute',
				uninstalled_at = uninstalled_at - $1 * INTERVAL '1 minute'`, minutes)
			return err
		}
	}

	for _, step := range []struct {
		name           string
		do             func() error
		total, current int
	}{
		{"uninstall with no install", uninstall, 0, 0},
		{"install", install("1"), 1, 1},
		{"repeat install", install("1"), 1, 1},
		{"upgrade", upgrade("2"), 1, 1},
		{"uninstall", uninstall, 1, 0},
		{"repeat uninstall", uninstall, 1, 0},
		{"install right after", install("3"), 1, 1},
		{"uninstall again", uninstall, 1, 0},
		{"wait 9 minutes", wait(9), 1, 0},
		{"upgrade after 9 minutes", upgrade("4"), 1, 1},
		{"uninstall a third time", uninstall, 1, 0},
		{"wait 11 minutes", wait(11), 1, 0},
		{"install after 11 minutes", install(""), 2, 1},
		{"uninstall a fourth time", uninstall, 2, 0},
		{"install continues the last one", install("5"), 2, 1},
		{"uninstall a fifth time", uninstall, 2, 0},
		{"wait an hour", wait(60), 2, 0},
		{"upgrade without the app", upgrade("6"), 3, 1},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if total, current := countInstalls(t, db, "winery"); total != step.total || current != step.current {
			t.Errorf("%s: got %d installs, %d current, want %d and %d", step.name, total, current, step.total, step.current)
		}
	}

	const want = "uninstall, install 1, install 1, upgrade 2, uninstall, uninstall, install 3, uninstall, upgrade 4, " +
		"uninstall, install, uninstall, install 5, uninstall, upgrade 6"
	if got := events(t, db, "winery"); got != want {
		t.Errorf("events: got %s\nwant %s", got, want)
	}

	if err := RecordDataDeleted(db, "winery"); err != nil {
		t.Fatal(err)
	}
	if got := events(t, db, "winery"); got != want+", data_deleted" {
		t.Errorf("events after deleting the data: got %s", got)
	}
}

func TestSyncInstalls(t *testing.T) {
	db := testDB(t)
	addInstall(t, db, "tracked", "2026-01-05 12:00", "")
	addInstall(t, db, "missed-uninstall", "2026-01-05 12:00", "")
	addInstall(t, db, "came-back", "2026-01-05 12:00", "2026-01-07 12:00")
	addInstall(t, db, "kept-first-date", "2026-01-05 12:00", "2026-01-07 12:00")

	const users = `
	SELECT * FROM (VALUES
		('tracked', '2025-06-01 12:00-07'::timestamptz),
		('came-back', '2026-02-01 12:00-08'),
		('kept-first-date', '2026-01-05 12:00-08'),
		('from-before-tracking', '2024-03-02 12:00-08'),
		('no-date', NULL)
	) AS users (tenant, createdAt)`

	added, ended, err := SyncInstalls(db, users)
	if err != nil {
		t.Fatal(err)
	}
	if added != 4 || ended != 1 {
		t.Errorf("got %d added, %d ended, want 4 and 1", added, ended)
	}
	for tenant, want := range map[string][2]int{
		"tracked": {1, 1}, "missed-uninstall": {1, 0}, "came-back": {2, 1}, "kept-first-date": {2, 1},
		"from-before-tracking": {1, 1}, "no-date": {1, 1},
	} {
		if total, current := countInstalls(t, db, tenant); total != want[0] || current != want[1] {
			t.Errorf("%s: got %d installs, %d current, want %d and %d", tenant, total, current, want[0], want[1])
		}
	}

	for tenant, want := range map[string]string{
		"from-before-tracking": "2024-03-02 12:00", // The app's own date.
		"kept-first-date":      "2026-01-07 12:00", // Not before they uninstalled.
	} {
		for _, query := range []string{
			"SELECT installed_at FROM tenant_installs WHERE tenant = $1 AND uninstalled_at IS NULL",
			"SELECT happened_at FROM tenant_events WHERE tenant = $1 AND event = 'install'",
		} {
			var installedAt time.Time
			if err := db.QueryRow(query, tenant).Scan(&installedAt); err != nil {
				t.Fatal(err)
			}
			if !installedAt.Equal(at(t, want)) {
				t.Errorf("%s: installed at %v, want %v", tenant, installedAt, want)
			}
		}
	}
	if got := events(t, db, "missed-uninstall"); got != "uninstall" {
		t.Errorf("events for the missed uninstall: got %q", got)
	}

	if added, ended, err := SyncInstalls(db, users); err != nil || added != 0 || ended != 0 {
		t.Errorf("syncing again: got %d added, %d ended, err %v, want no changes", added, ended, err)
	}
}

func TestUsage(t *testing.T) {
	db := testDB(t)
	var usage Usage

	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			usage.Add("winery", "files", 1)
			usage.Add("winery", "rows", 10)
			usage.Add("other", "files", 1)
		}()
	}
	wg.Wait()
	usage.Add("winery", "errors", 0)
	usage.Add("", "files", 1)

	closed := testDB(t)
	closed.Close()
	if err := usage.Flush(closed); err == nil {
		t.Fatal("expected an error saving to a closed database")
	}
	usage.Add("winery", "files", 1) // Joins the counts kept from the failed save.

	for range 2 { // The second has nothing left to save.
		if err := usage.Flush(db); err != nil {
			t.Fatal(err)
		}
	}
	usage.Add("winery", "rows", 5)
	if err := usage.Flush(db); err != nil {
		t.Fatal(err)
	}

	report, err := MonthReport(t.Context(), db, time.Now().In(zone).Format("2006-01"))
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]map[string]int64)
	for _, tenant := range report.Tenants {
		got[tenant.Tenant] = tenant.Usage
		if tenant.DaysActive != 1 {
			t.Errorf("%s: got %d active days, want 1", tenant.Tenant, tenant.DaysActive)
		}
	}
	want := map[string]map[string]int64{"winery": {"files": 51, "rows": 505}, "other": {"files": 50}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v want %v", got, want)
	}
}

func TestMonthReport(t *testing.T) {
	db := testDB(t)
	addInstall(t, db, "all-month", "2024-05-01 12:00", "")
	addInstall(t, db, "one-day", "2026-03-10 09:00", "2026-03-10 09:05")
	addInstall(t, db, "overnight", "2026-03-10 23:50", "2026-03-11 00:10")
	addInstall(t, db, "same-day-reinstall", "2026-03-20 09:00", "2026-03-20 10:00")
	addInstall(t, db, "same-day-reinstall", "2026-03-20 11:00", "2026-03-21 11:00")
	addInstall(t, db, "into-april", "2026-03-31 23:30", "2026-04-02 12:00") // Already April in UTC.
	addInstall(t, db, "gone-before", "2026-02-01 12:00", "2026-02-28 23:59")
	addInstall(t, db, "came-back", "2026-01-05 12:00", "2026-02-10 12:00")
	addInstall(t, db, "came-back", "2026-03-30 12:00", "2026-04-05 12:00")
	addInstall(t, db, "came-back", "2026-04-10 12:00", "")
	addInstall(t, db, "not-yet", "2026-04-01 00:00", "")

	for _, row := range []struct {
		day, tenant, metric string
		count               int
	}{
		{"2026-02-28", "all-month", "files", 100},
		{"2026-03-01", "all-month", "files", 1},
		{"2026-03-31", "all-month", "files", 2},
		{"2026-03-31", "all-month", "rows", 40},
		{"2026-04-01", "all-month", "files", 100},
	} {
		if _, err := db.Exec("INSERT INTO tenant_usage (day, tenant, metric, count) VALUES ($1::text::date, $2, $3, $4)", row.day, row.tenant, row.metric, row.count); err != nil {
			t.Fatal(err)
		}
	}

	report, err := MonthReport(t.Context(), db, "2026-03")
	if err != nil {
		t.Fatal(err)
	}

	days := make(map[string]int)
	for _, tenant := range report.Tenants {
		days[tenant.Tenant] = tenant.DaysInstalled
	}
	want := map[string]int{"all-month": 31, "one-day": 1, "overnight": 2, "same-day-reinstall": 2, "into-april": 1, "came-back": 2}
	if !reflect.DeepEqual(days, want) {
		t.Errorf("days installed: got %v want %v", days, want)
	}

	var out strings.Builder
	if err := report.Write(&out); err != nil {
		t.Fatal(err)
	}
	wantTable := `March 2026

TENANT               DAYS INSTALLED   DAYS ACTIVE   FILES   ROWS   INSTALLED
all-month            31               2             3       40     2024-05-01 to now
came-back            2                0             0       0      2026-01-05 to 2026-02-10, 2026-03-30 to 2026-04-05
into-april           1                0             0       0      2026-03-31 to 2026-04-02
one-day              1                0             0       0      2026-03-10 to 2026-03-10
overnight            2                0             0       0      2026-03-10 to 2026-03-11
same-day-reinstall   2                0             0       0      2026-03-20 to 2026-03-20, 2026-03-20 to 2026-03-21

Tenants: 6 | Installs: 6 | Uninstalls: 4
`
	if out.String() != wantTable {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), wantTable)
	}
}

func TestDaysInstalledStopsAtToday(t *testing.T) {
	installs := []Install{{From: "2025-01-01"}}
	if got := daysInstalled(installs, at(t, "2026-03-01 00:00"), "2026-03-10"); got != 10 {
		t.Errorf("got %d days on the 10th, want 10", got)
	}
}

func TestLastMonth(t *testing.T) {
	start, err := parseMonth(LastMonth())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := start.AddDate(0, 1, 0).Format("2006-01"), time.Now().In(zone).Format("2006-01"); got != want {
		t.Errorf("the month after last month: got %s want %s", got, want)
	}
}

func TestHandlerAndFetch(t *testing.T) {
	db := testDB(t)
	addInstall(t, db, "winery", "2026-03-10 09:00", "2026-03-11 09:00")
	addInstall(t, db, "still-here", "2026-03-10 09:00", "")
	if _, err := db.Exec("INSERT INTO tenant_usage (day, tenant, metric, count) VALUES ('2026-03-10', 'winery', 'files', 3)"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Handler(db, "secret"))
	defer srv.Close()
	noToken := httptest.NewServer(Handler(db, ""))
	defer noToken.Close()

	want, err := MonthReport(t.Context(), db, "2026-03")
	if err != nil {
		t.Fatal(err)
	}
	got, err := Fetch(t.Context(), srv.Client(), srv.URL, "secret", "2026-03")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fetched report: got %+v want %+v", got, want)
	}

	// A month with nothing in it is still a report.
	if empty, err := Fetch(t.Context(), srv.Client(), srv.URL, "secret", "2020-01"); err != nil || len(empty.Tenants) != 0 {
		t.Errorf("empty month: got %+v, err %v", empty, err)
	}

	for name, tc := range map[string]struct{ url, token, month, want string }{
		"wrong token":          {srv.URL, "wrong", "2026-03", "401"},
		"no token":             {srv.URL, "", "2026-03", "401"},
		"server without token": {noToken.URL, "", "2026-03", "401"},
		"bad month":            {srv.URL, "secret", "March", "400"},
	} {
		if _, err := Fetch(t.Context(), srv.Client(), tc.url, tc.token, tc.month); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got error %v, want status %s", name, err, tc.want)
		}
	}

	// Without a month it's last month's.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	Handler(db, "secret").ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"month":"`+LastMonth()+`"`) {
		t.Errorf("no month: got %s", rec.Body)
	}
}
