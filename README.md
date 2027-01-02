# tenantstats

![Tests](https://github.com/Amnesiac9/tenantstats/actions/workflows/tests.yml/badge.svg?branch=main)

Go package that tracks when tenants install and uninstall a [Commerce7](https://commerce7.com/) app, how much they use it and how much they have stored, with a monthly report. It uses Postgres, and only stores tenant ids, times and counts.

```
March 2026

TENANT       DAYS INSTALLED   DAYS ACTIVE   FILES   OPENS   RECORDS   STORED   INSTALLED
big-winery   31               9             14      22      84210     61 MB    2024-03-02 to now
just-trying  2                1             1       3       120       96 KB    2026-03-10 to 2026-03-11

Tenants: 2 | Installs: 1 | Uninstalls: 1
```

- **Days installed** counts any part of a day.
- **Days active** is days with any usage.
- **Records** and **stored** are the rows the tenant has in the app's tables and their share of the size on disk, at the last count of the month. They're only there if the app counts storage.
- **Installed** has every install up to the end of the month, including earlier ones for a tenant that came back.
- Days and months are Pacific time.

## Setup

```
go get github.com/Amnesiac9/tenantstats@latest
```

1. Create the tables in [schema.sql](schema.sql). It's written as a [goose](https://github.com/pressly/goose) migration.

2. Record installs, upgrades and uninstalls when Commerce7 sends them. The version is the app's version in Commerce7, and can be empty.

   ```go
   err := tenantstats.RecordInstall(db, tenant, "3")
   err := tenantstats.RecordUpgrade(db, tenant, "4")
   err := tenantstats.RecordUninstall(db, tenant)
   ```

   Each one is saved with its time in `tenant_events`. An install within 10 minutes of an uninstall continues the same one in the report, since Commerce7 can run an upgrade as an uninstall and then an install.

   When the app deletes an uninstalled tenant's data, record that too:

   ```go
   err := tenantstats.RecordDataDeleted(db, tenant)
   ```

3. On startup, sync the installs with the app's own list of tenants. This adds everyone who installed before tracking, and fixes any install or uninstall that failed to record. The query returns the tenant and install time of everyone who has the app now.

   ```go
   added, ended, err := tenantstats.SyncInstalls(db, "SELECT tenant, createdAt FROM users")
   ```

   If the app keeps a tenant's row after they uninstall, leave those out.

4. Count whatever counts as usage. Each metric gets its own column in the report.

   ```go
   var usage tenantstats.Usage

   usage.Start(db, func(err error) { log.Println(err) }) // On startup
   usage.Add(tenant, "files", 1)                         // Anywhere
   err := usage.Flush(db)                                // On shutdown
   ```

   `Add` only updates a map. The totals are saved in one statement a minute, so a crash loses up to a minute of counts.

5. Optional: count what each tenant has stored, once a day. A table without a `tenant` column needs a query that returns the tenant of every row.

   ```go
   tenantstats.StartStorage(db, []tenantstats.Table{
       {Name: "customers"},
       {Name: "customer_emails", Tenants: "SELECT c.tenant FROM customer_emails e JOIN customers c ON c.id = e.customer_id"},
   }, func(err error) { log.Println(err) })
   ```

## Updating from v0.1

Run [upgrade_v0.2.sql](upgrade_v0.2.sql) before deploying the new version. It adds the tables for events and storage, with events for the installs that are already there. `RecordInstall` also takes the app's version now.

## Getting the report

From the command line, with the database in `DB_STRING`. Leave out `-month` for last month.

```
go run github.com/Amnesiac9/tenantstats/cmd/tenantreport -month 2026-03
```

In code:

```go
report, err := tenantstats.MonthReport(ctx, db, "2026-03")
```

Over HTTP, as JSON. The report lists every tenant, so use a long random token.

```go
http.Handle("/stats", tenantstats.Handler(db, token))

report, err := tenantstats.Fetch(ctx, http.DefaultClient, "https://example.com/stats", token, "2026-03")
```

## Tests

They need a Postgres database in `DB_STRING`. Any one works, since they only create temporary tables.
