// Package tenantstats tracks when tenants install and uninstall a Commerce7 app and counts what
// they do in it, for a monthly report. It stores tenant ids, times and counts, and no personal info.
//
// It uses the Postgres tables in schema.sql.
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

// Commerce7 can run an upgrade as an uninstall and then an install, so an install this soon after an
// uninstall continues the one before it.
const upgradeWindow = "10 minutes"

// Days and months in the report start at midnight in this time zone.
var zone = loadZone("America/Los_Angeles")

func loadZone(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return loc
}

// RecordInstall saves that the tenant installed the app. A repeat install doesn't restart the count, and
// neither does one within 10 minutes of an uninstall. appVersion can be empty.
func RecordInstall(db *sql.DB, tenant, appVersion string) error {
	if err := recordInstalled(db, "install", tenant, appVersion); err != nil {
		return fmt.Errorf("recording install: %w", err)
	}
	return nil
}

// RecordUpgrade saves that the tenant moved to another version of the app. It counts as an install if
// they didn't have it. appVersion is the new one, and can be empty.
func RecordUpgrade(db *sql.DB, tenant, appVersion string) error {
	if err := recordInstalled(db, "upgrade", tenant, appVersion); err != nil {
		return fmt.Errorf("recording upgrade: %w", err)
	}
	return nil
}

func recordInstalled(db *sql.DB, event, tenant, appVersion string) error {
	_, err := exec(db, `
	WITH event AS (
		INSERT INTO tenant_events (tenant, event, app_version) VALUES ($1::text, $2::text, $3::text)
	), continued AS (
		UPDATE tenant_installs SET uninstalled_at = NULL
		WHERE uninstalled_at > NOW() - INTERVAL '`+upgradeWindow+`' AND id = (
			SELECT id FROM tenant_installs WHERE tenant = $1::text
			ORDER BY uninstalled_at DESC NULLS FIRST LIMIT 1
		)
		RETURNING id
	)
	INSERT INTO tenant_installs (tenant)
	SELECT $1::text WHERE NOT EXISTS (SELECT 1 FROM continued)
	ON CONFLICT DO NOTHING`, tenant, event, appVersion)
	return err
}

// RecordUninstall saves that the tenant uninstalled the app.
func RecordUninstall(db *sql.DB, tenant string) error {
	_, err := exec(db, `
	WITH event AS (
		INSERT INTO tenant_events (tenant, event) VALUES ($1::text, 'uninstall')
	)
	UPDATE tenant_installs SET uninstalled_at = NOW()
	WHERE tenant = $1::text AND uninstalled_at IS NULL`, tenant)
	if err != nil {
		return fmt.Errorf("recording uninstall: %w", err)
	}
	return nil
}

// RecordDataDeleted saves that the app deleted an uninstalled tenant's data.
func RecordDataDeleted(db *sql.DB, tenant string) error {
	_, err := exec(db, `INSERT INTO tenant_events (tenant, event) VALUES ($1, 'data_deleted')`, tenant)
	if err != nil {
		return fmt.Errorf("recording deleted data: %w", err)
	}
	return nil
}

// SyncInstalls matches the recorded installs to the tenants the app has now. Run it at startup. It
// adds tenants who installed before this was tracked, and catches any install or uninstall that
// failed to record. Those uninstalls get the current time, since the real one isn't known.
//
// installedQuery returns the tenant and install time of everyone who has the app, such as
// "SELECT tenant, createdAt FROM users". If the app keeps a tenant after they uninstall, leave those
// out. Returns how many installs it added and ended.
func SyncInstalls(db *sql.DB, installedQuery string) (added, ended int64, err error) {
	// The app's time can be from before an earlier uninstall, if it keeps the first one.
	added, err = exec(db, `
	WITH added AS (
		INSERT INTO tenant_installs (tenant, installed_at)
		SELECT app.tenant, GREATEST(COALESCE(app.installed_at, NOW()), (
			SELECT MAX(uninstalled_at) FROM tenant_installs i WHERE i.tenant = app.tenant
		))
		FROM (`+installedQuery+`) AS app (tenant, installed_at)
		ON CONFLICT DO NOTHING
		RETURNING tenant, installed_at
	)
	INSERT INTO tenant_events (tenant, event, happened_at)
	SELECT tenant, 'install', installed_at FROM added`)
	if err != nil {
		return 0, 0, fmt.Errorf("adding missing installs: %w", err)
	}

	ended, err = exec(db, `
	WITH ended AS (
		UPDATE tenant_installs i SET uninstalled_at = NOW()
		WHERE i.uninstalled_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM (`+installedQuery+`) AS app (tenant, installed_at) WHERE app.tenant = i.tenant
		)
		RETURNING tenant, uninstalled_at
	)
	INSERT INTO tenant_events (tenant, event, happened_at)
	SELECT tenant, 'uninstall', uninstalled_at FROM ended`)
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
