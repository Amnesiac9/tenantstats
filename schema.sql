-- When tenants had the app installed and how much they used it. Only tenant ids, times and counts.
--
-- Nothing here should reference the app's own table of tenants. Uninstalling usually deletes that
-- row, and these have to outlive it.

-- +goose Up

-- One row per install. A tenant that uninstalls and comes back gets a new row.
CREATE TABLE tenant_installs (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant         VARCHAR(128) NOT NULL,
    installed_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    uninstalled_at TIMESTAMPTZ -- NULL while it's installed.
);

-- A tenant can only have the app installed once at a time.
CREATE UNIQUE INDEX tenant_installs_current ON tenant_installs (tenant) WHERE uninstalled_at IS NULL;

-- Daily totals. Each app picks its own metrics (files, rows, orders synced...).
CREATE TABLE tenant_usage (
    day    DATE NOT NULL,
    tenant VARCHAR(128) NOT NULL,
    metric VARCHAR(64) NOT NULL,
    count  BIGINT NOT NULL,
    PRIMARY KEY (day, tenant, metric)
);

-- +goose Down
DROP TABLE tenant_usage;
DROP TABLE tenant_installs;
