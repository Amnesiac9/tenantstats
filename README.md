# tenantstats

![Tests](https://github.com/Amnesiac9/tenantstats/actions/workflows/tests.yml/badge.svg?branch=main)

Go package that tracks when tenants install and uninstall a [Commerce7](https://commerce7.com/) app and how much they use it, with a monthly report. It uses Postgres, and only stores tenant ids, times and counts.

```
March 2026

TENANT       DAYS INSTALLED   DAYS ACTIVE   FILES   OPENS   INSTALLED
big-winery   31               9             14      22      2024-03-02 to now
just-trying  2                1             1       3       2026-03-10 to 2026-03-11

Tenants: 2 | Installs: 1 | Uninstalls: 1
```

- **Days installed** counts any part of a day.
- **Days active** is days with any usage.
- **Installed** has every install up to the end of the month, including earlier ones for a tenant that came back.
- Days and months are Pacific time.

## Setup

```
go get github.com/Amnesiac9/tenantstats@latest
```

1. Create the tables in [schema.sql](schema.sql). It's written as a [goose](https://github.com/pressly/goose) migration.

2. Record installs and uninstalls when Commerce7 sends them:

   ```go
   err := tenantstats.RecordInstall(db, tenant)
   err := tenantstats.RecordUninstall(db, tenant)
   ```

3. On startup, sync the installs with the app's own list of tenants. This adds everyone who installed before tracking, and fixes any install or uninstall that failed to record. The query returns the tenant and install time of everyone who has the app now.

   ```go
   added, ended, err := tenantstats.SyncInstalls(db, "SELECT tenant, createdAt FROM users")
   ```

4. Count whatever counts as usage. Each metric gets its own column in the report.

   ```go
   var usage tenantstats.Usage

   usage.Start(db, func(err error) { log.Println(err) }) // On startup
   usage.Add(tenant, "files", 1)                         // Anywhere
   err := usage.Flush(db)                                // On shutdown
   ```

   `Add` only updates a map. The totals are saved in one statement a minute, so a crash loses up to a minute of counts.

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
