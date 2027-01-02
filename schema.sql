-- When tenants had the app installed, how much they used it and how much they have stored. Only tenant
-- ids, times and counts.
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

-- Every install, upgrade and uninstall, and when an uninstalled tenant's data was deleted. Rows are only
-- ever added.
CREATE TABLE tenant_events (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant      VARCHAR(128) NOT NULL,
    event       VARCHAR(16) NOT NULL CHECK (event IN ('install', 'upgrade', 'uninstall', 'data_deleted')),
    app_version VARCHAR(32) NOT NULL DEFAULT '', -- What an install or upgrade was for, if it's known.
    happened_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX tenant_events_tenant ON tenant_events (tenant, happened_at);

-- How much each tenant has stored in each of the app's tables. It's counted once a day, and a month keeps
-- its last count.
CREATE TABLE tenant_storage (
    month      DATE NOT NULL, -- The first day of it.
    tenant     VARCHAR(128) NOT NULL,
    table_name VARCHAR(64) NOT NULL,
    row_count  BIGINT NOT NULL,
    bytes      BIGINT NOT NULL, -- The tenant's share of the table's size on disk, by rows.
    counted_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (month, tenant, table_name)
);

-- +goose Down
DROP TABLE tenant_storage;
DROP TABLE tenant_events;
DROP TABLE tenant_usage;
DROP TABLE tenant_installs;
