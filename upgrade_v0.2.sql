-- For a database that has the tables from v0.1. New ones only need schema.sql.

-- +goose Up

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

-- The installs and uninstalls from before there were events.
INSERT INTO tenant_events (tenant, event, happened_at)
SELECT tenant, 'install', installed_at FROM tenant_installs
UNION ALL
SELECT tenant, 'uninstall', uninstalled_at FROM tenant_installs WHERE uninstalled_at IS NOT NULL
ORDER BY 3;

-- +goose Down
DROP TABLE tenant_storage;
DROP TABLE tenant_events;
