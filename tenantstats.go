// Package tenantstats tracks when tenants install and uninstall a Commerce7 app and counts what
// they do in it, for a monthly report. It stores tenant ids, times and counts, and no personal info.
//
// It uses two Postgres tables, in schema.sql.
package tenantstats

import (
	"context"
	"database/sql"
	"fmt"
	"time"
	_ "time/tzdata" // So the time zone loads on a host that doesn't have the tz database.
)

// Keeps a slow database from holding up an install or a shutdown.
const dbTimeout = 3 * time.Second

// Days and months in the report start at midnight in this time zone.
var zone = loadZone("America/Los_Angeles")

func loadZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// RecordInstall saves that the tenant installed the app. It does nothing if they already have it,
// so a repeat install or an upgrade doesn't restart the count.
func RecordInstall(db *sql.DB, tenant string) error {
	_, err := exec(db, `INSERT INTO tenant_installs (tenant) VALUES ($1) ON CONFLICT DO NOTHING`, tenant)
	if err != nil {
		return fmt.Errorf("recording install: %w", err)
	}
	return nil
}

// RecordUninstall saves that the tenant uninstalled the app.
func RecordUninstall(db *sql.DB, tenant string) error {
	_, err := exec(db, `
	UPDATE tenant_installs SET uninstalled_at = NOW()
	WHERE tenant = $1 AND uninstalled_at IS NULL`, tenant)
	if err != nil {
		return fmt.Errorf("recording uninstall: %w", err)
	}
	return nil
}

// SyncInstalls matches the recorded installs to the tenants the app has now. Run it at startup. It
// adds tenants who installed before this was tracked, and catches any install or uninstall that
// failed to record. Those uninstalls get the current time, since the real one isn't known.
//
// installedQuery returns the tenant and install time of everyone who has the app, such as
// "SELECT tenant, createdAt FROM users". Returns how many installs it added and ended.
func SyncInstalls(db *sql.DB, installedQuery string) (added, ended int64, err error) {
	added, err = exec(db, `
	INSERT INTO tenant_installs (tenant, installed_at)
	SELECT app.tenant, COALESCE(app.installed_at, NOW())
	FROM (`+installedQuery+`) AS app (tenant, installed_at)
	ON CONFLICT DO NOTHING`)
	if err != nil {
		return 0, 0, fmt.Errorf("adding missing installs: %w", err)
	}

	ended, err = exec(db, `
	UPDATE tenant_installs i SET uninstalled_at = NOW()
	WHERE i.uninstalled_at IS NULL AND NOT EXISTS (
		SELECT 1 FROM (`+installedQuery+`) AS app (tenant, installed_at) WHERE app.tenant = i.tenant
	)`)
	if err != nil {
		return added, 0, fmt.Errorf("ending installs of removed tenants: %w", err)
	}
	return added, ended, nil
}

// exec runs a statement and returns how many rows it changed.
func exec(db *sql.DB, query string, args ...any) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dbTimeout)
	defer cancel()

	result, err := db.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
