package tenantstats

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

// Report is every tenant that had the app installed or used it in a month.
type Report struct {
	Month   string         `json:"month"`   // Like 2026-12.
	Metrics []string       `json:"metrics"` // Every metric used that month, sorted.
	Tenants []TenantReport `json:"tenants"` // Sorted by tenant.
}

type TenantReport struct {
	Tenant        string           `json:"tenant"`
	Installs      []Install        `json:"installs"`      // Every install up to the end of the month, oldest first.
	DaysInstalled int              `json:"daysInstalled"` // Days in the month they had the app, counting partial days.
	DaysActive    int              `json:"daysActive"`    // Days in the month with any usage.
	Usage         map[string]int64 `json:"usage"`         // The month's total for each metric.

	// What they had stored in each table at the end of the month. Empty if the app doesn't count it.
	Storage map[string]Stored `json:"storage,omitempty"`
}

// Stored is what the tenant had stored in every table together.
func (t TenantReport) Stored() Stored {
	var total Stored
	for _, stored := range t.Storage {
		total.Rows += stored.Rows
		total.Bytes += stored.Bytes
	}
	return total
}

// HasStorage is true if the app counts what its tenants have stored.
func (r *Report) HasStorage() bool {
	return slices.ContainsFunc(r.Tenants, func(t TenantReport) bool { return len(t.Storage) > 0 })
}

// Install is the first and last day of an install, like 2026-12-10.
type Install struct {
	From string `json:"from"`
	To   string `json:"to,omitempty"` // Empty while it's installed.
}

func (i Install) String() string {
	if i.To == "" {
		return i.From + " to now"
	}
	return i.From + " to " + i.To
}

// StartedIn is true if the tenant installed the app in the month (like 2026-12).
func (i Install) StartedIn(month string) bool {
	return strings.HasPrefix(i.From, month+"-")
}

// EndedIn is true if the tenant uninstalled the app in the month (like 2026-12).
func (i Install) EndedIn(month string) bool {
	return strings.HasPrefix(i.To, month+"-")
}

// LastMonth returns last month, like 2026-12.
func LastMonth() string {
	now := time.Now().In(zone)
	return time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, zone).Format("2006-01")
}

func parseMonth(month string) (time.Time, error) {
	start, err := time.ParseInLocation("2006-01", month, zone)
	if err != nil {
		return start, fmt.Errorf("month should look like 2026-12, got %q", month)
	}
	return start, nil
}

// MonthReport builds the report for a month like 2026-12. The current month counts up to today.
func MonthReport(ctx context.Context, db *sql.DB, month string) (*Report, error) {
	start, err := parseMonth(month)
	if err != nil {
		return nil, err
	}
	next := start.AddDate(0, 1, 0)

	tenants := make(map[string]*TenantReport)
	tenant := func(name string) *TenantReport {
		if tenants[name] == nil {
			tenants[name] = &TenantReport{Tenant: name, Installs: []Install{}, Usage: make(map[string]int64)}
		}
		return tenants[name]
	}

	// Tenants that had it during the month, with their earlier installs too.
	installs, err := db.QueryContext(ctx, `
	SELECT tenant, installed_at, uninstalled_at
	FROM tenant_installs
	WHERE installed_at < $2 AND tenant IN (
		SELECT tenant FROM tenant_installs
		WHERE installed_at < $2 AND (uninstalled_at IS NULL OR uninstalled_at >= $1)
	)
	ORDER BY installed_at`, start, next)
	if err != nil {
		return nil, fmt.Errorf("getting installs: %w", err)
	}
	defer installs.Close()
	for installs.Next() {
		var name string
		var from time.Time
		var to sql.NullTime
		if err := installs.Scan(&name, &from, &to); err != nil {
			return nil, fmt.Errorf("reading installs: %w", err)
		}
		install := Install{From: formatDay(from)}
		if to.Valid {
			install.To = formatDay(to.Time)
		}
		t := tenant(name)
		t.Installs = append(t.Installs, install)
	}
	if err := installs.Err(); err != nil {
		return nil, fmt.Errorf("reading installs: %w", err)
	}

	metrics := make(map[string]bool)
	activeDays := make(map[string]map[string]bool) // Tenant, then day.
	usage, err := db.QueryContext(ctx, `
	SELECT day::text, tenant, metric, count
	FROM tenant_usage
	WHERE day >= $1::text::date AND day < $2::text::date`, formatDay(start), formatDay(next))
	if err != nil {
		return nil, fmt.Errorf("getting usage: %w", err)
	}
	defer usage.Close()
	for usage.Next() {
		var day, name, metric string
		var count int64
		if err := usage.Scan(&day, &name, &metric, &count); err != nil {
			return nil, fmt.Errorf("reading usage: %w", err)
		}
		tenant(name).Usage[metric] += count
		metrics[metric] = true
		if activeDays[name] == nil {
			activeDays[name] = make(map[string]bool)
		}
		activeDays[name][day] = true
	}
	if err := usage.Err(); err != nil {
		return nil, fmt.Errorf("reading usage: %w", err)
	}

	if err := addStorage(ctx, db, start, tenants); err != nil {
		return nil, err
	}

	report := &Report{Month: month, Metrics: sortedKeys(metrics), Tenants: []TenantReport{}}
	for _, name := range sortedKeys(tenants) {
		t := tenants[name]
		t.DaysInstalled = daysInstalled(t.Installs, start, formatDay(time.Now()))
		t.DaysActive = len(activeDays[name])
		report.Tenants = append(report.Tenants, *t)
	}
	return report, nil
}

func formatDay(t time.Time) string {
	return t.In(zone).Format(time.DateOnly)
}

// sortedKeys returns the map's keys in order, or an empty slice if there aren't any.
func sortedKeys[V any](m map[string]V) []string {
	keys := slices.AppendSeq([]string{}, maps.Keys(m))
	slices.Sort(keys)
	return keys
}

// daysInstalled counts the days of the month the app was installed, up to today. Any part of a day
// counts as one, and a day shared by two installs only counts once.
func daysInstalled(installs []Install, start time.Time, today string) int {
	count := 0
	for date := start; date.Month() == start.Month(); date = date.AddDate(0, 0, 1) {
		day := formatDay(date)
		if slices.ContainsFunc(installs, func(i Install) bool {
			to := i.To
			if to == "" {
				to = today
			}
			return i.From <= day && day <= to
		}) {
			count++
		}
	}
	return count
}

// Write prints the report as a table, with a column for each metric.
func (r *Report) Write(w io.Writer) error {
	start, err := parseMonth(r.Month)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "%s\n\n", start.Format("January 2006"))

	table := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	header := []string{"TENANT", "DAYS INSTALLED", "DAYS ACTIVE"}
	for _, metric := range r.Metrics {
		header = append(header, strings.ToUpper(metric))
	}
	hasStorage := r.HasStorage()
	if hasStorage {
		header = append(header, "RECORDS", "STORED")
	}
	fmt.Fprintln(table, strings.Join(append(header, "INSTALLED"), "\t"))

	installed, uninstalled := 0, 0
	for _, t := range r.Tenants {
		row := []string{t.Tenant, strconv.Itoa(t.DaysInstalled), strconv.Itoa(t.DaysActive)}
		for _, metric := range r.Metrics {
			row = append(row, strconv.FormatInt(t.Usage[metric], 10))
		}
		if hasStorage {
			stored := t.Stored()
			row = append(row, strconv.FormatInt(stored.Rows, 10), stored.Size())
		}

		var dates []string
		for _, install := range t.Installs {
			dates = append(dates, install.String())
			if install.StartedIn(r.Month) {
				installed++
			}
			if install.EndedIn(r.Month) {
				uninstalled++
			}
		}
		fmt.Fprintln(table, strings.Join(append(row, strings.Join(dates, ", ")), "\t"))
	}
	if err := table.Flush(); err != nil {
		return err
	}

	_, err = fmt.Fprintf(w, "\nTenants: %d | Installs: %d | Uninstalls: %d\n", len(r.Tenants), installed, uninstalled)
	return err
}
